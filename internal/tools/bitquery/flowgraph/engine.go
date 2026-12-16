// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package flowgraph

// The counterparties method. One call parses the 1–50 address set, the
// direction and filters, resolves the window to fixed instants, renders the
// chain's statement with built literals, runs it once through the shared runner,
// and shapes the top-K counterparties plus the below_cutoff remainder derived
// from the statement's WITH TOTALS row. The keyset cursor is a following change;
// the label filters are carried here and applied by the output shaping.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/googleapis/mcp-toolbox/internal/tools"
	"github.com/googleapis/mcp-toolbox/internal/tools/bitquery/chainexec"
	"github.com/googleapis/mcp-toolbox/internal/util"
)

const (
	// headerSender is the X-Bitquery-Table of the counterparties read: bare, as
	// the risk report names it; the database is set by the source's own header.
	headerSender = "transfers_sender"
	maxAddresses = 50
	defaultDays  = 90
	defaultLimit = 100
	maxLimit     = 1000
	// The UTXO per-side window: the newest defaultMaxTxs spends and receipts of the
	// address, capped at maxMaxTxs. Only the UTXO statements read it.
	defaultMaxTxs = 1000
	maxMaxTxs     = 2000
)

// Budget bounds a call: its deadline, and one statement's time and rows. The
// row budget is per call (one statement today, so it equals the statement cap).
type Budget struct {
	DeadlineSeconds     int   `yaml:"deadline_s"`
	StatementMaxSeconds int   `yaml:"statement_max_seconds"`
	StatementMaxRows    int64 `yaml:"statement_max_rows"`
	ReportRowsBudget    int64 `yaml:"report_rows_budget"`
}

func (b Budget) withDefaults() Budget {
	if b.DeadlineSeconds <= 0 {
		b.DeadlineSeconds = 60
	}
	if b.StatementMaxSeconds <= 0 {
		b.StatementMaxSeconds = 60
	}
	if b.StatementMaxRows <= 0 {
		b.StatementMaxRows = 100_000_000
	}
	if b.ReportRowsBudget <= 0 {
		b.ReportRowsBudget = 100_000_000
	}
	return b
}

func agentErr(format string, args ...any) util.ToolboxError {
	return util.NewAgentError(fmt.Sprintf(format, args...), nil)
}

// indefiniteArticle returns the English indefinite article for word: "an" before a
// vowel-initial word, "a" otherwise. It keeps a user-facing error grammatical whatever
// the chain name is; chain names are lowercase ASCII with no "hour"/"honest" exception,
// so a first-letter vowel test is enough.
func indefiniteArticle(word string) string {
	if word == "" {
		return "a"
	}
	switch word[0] {
	case 'a', 'e', 'i', 'o', 'u':
		return "an"
	}
	return "a"
}

// request is one parsed, validated call.
type request struct {
	chain           string
	addrs           []string // normalized, de-duplicated, valid, capped at 50
	invalid         []string
	requested       int
	groupBy         string
	direction       string // in | out | both
	wStart, wEnd    time.Time
	includeInternal int
	includeZero     int
	token           string // "" = all, else the chain's token key (EVM: 40 lower-hex, no 0x)
	minUsd          float64
	limit           int
	maxTxs          int // UTXO per-side window cap (newest spends / receipts); account chains ignore it
	// labelTypes / excludeLabelTypes are carried for the output shaping to filter
	// counterparties by their labels; they do not reach the SQL.
	labelTypes        []string
	excludeLabelTypes []string
	format            string
	// cursor is the raw page token as given; cur is it decoded and validated
	// against this request's bind hash (nil = the first page). group_by=address
	// only.
	cursor string
	cur    *cursorKey
}

// keepSender / keepReceiver turn the direction into the two statement arms.
func (r request) keepSender() bool   { return r.direction == "both" || r.direction == "out" }
func (r request) keepReceiver() bool { return r.direction == "both" || r.direction == "in" }

func (t Tool) run(ctx context.Context, p map[string]any) (any, util.ToolboxError) {
	start := time.Now()
	if t.chains == nil || t.labels == nil {
		return nil, util.NewClientServerError("the counterparties tool is not initialized with its sources", 500, nil)
	}
	req, terr := t.parse(p)
	if terr != nil {
		return nil, terr
	}
	codec, _ := codecFor(req.chain)
	setLit, err := codec.setLiteral(req.addrs)
	if err != nil {
		return nil, agentErr("%v", err)
	}
	vars := stmtVars{
		SetLiteral:       setLit,
		WStart:           sqlTime(req.wStart),
		WEnd:             sqlTime(req.wEnd),
		IncludeInternal:  req.includeInternal,
		IncludeZeroValue: req.includeZero,
		KeepSender:       req.keepSender(),
		KeepReceiver:     req.keepReceiver(),
		TokenFilter:      req.token,
		MultiAddr:        len(req.addrs) > 1,
		TopK:             req.limit,
		MinUsd:           formatFloat(req.minUsd),
		MaxTxs:           req.maxTxs,
	}
	if req.cur != nil {
		vars.Cursor = true
		vars.CurRowNull = req.cur.RowNull
		vars.CurUsd = formatFloat(req.cur.UsdRank)
		vars.CurTsum = req.cur.Tsum
		vars.CurAddr = req.cur.Addr
	}
	statement, err := render(t.stmts[req.chain], vars)
	if err != nil {
		return nil, util.ProcessGeneralError(err)
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(t.budget.DeadlineSeconds)*time.Second)
	defer cancel()
	ex := &chainexec.Exec{
		Src:                 t.chains[req.chain],
		StatementMaxSeconds: t.budget.StatementMaxSeconds,
		StatementMaxRows:    t.budget.StatementMaxRows,
		ReportRowsBudget:    t.budget.ReportRowsBudget,
	}
	maxRows, err := ex.MaxRows()
	if err != nil {
		return nil, util.ProcessGeneralError(err)
	}
	// The generated statement carries no SETTINGS or FORMAT; the runner forces
	// FORMAT JSON, and the budget is applied here so max_execution_time is the
	// time left before the call's deadline (lowering a setting is allowed on the
	// readonly=2 gateway user). short_circuit keeps the gated price lookups from
	// running on every bucket on the account chains; the legacy clusters (UTXO and
	// Solana, both CH 20.8) run an older ClickHouse that does not know that setting
	// (and have no gated lookup), so it is omitted there.
	statement += settingsClause(maxRows, ex.Secs(ctx), isLegacyCluster(codec))
	doc, qerr := ex.QueryDoc(ctx, "counterparties", headerSender, statement)
	if qerr != nil {
		// A stop on the budget (the call's deadline, or a rows/bytes/memory
		// overflow) is not a failure: return the finished work with Partial=1, a
		// narrowing hint, and NO cursor (AT11). A killed query returns an error,
		// not partial rows, so this page is summary-only. Any other error is a
		// real failure and propagates unchanged.
		if isStopError(ctx, qerr) {
			return t.partialResult(req, ex, start), nil
		}
		return nil, util.ProcessGeneralError(qerr)
	}

	// Labels for the returned counterparties (the top-K): group_by=address
	// attaches them per row; group_by=label_type totals the flow by each one's
	// primary type. Fetched once, over the returned page only.
	rows := chainexec.RowsOf(doc)
	// A no-coverage chain (cfg noCoverageChains, e.g. dash/arc) has no label data at
	// all: skip the labels statement entirely and mark every counterparty no_coverage
	// in the shaping. A covered chain with a counterparty that simply returns no row
	// reads `none`, not `no_coverage` — the distinction AT8 turns on.
	noCov := t.noCoverageChain(req.chain)
	var byAddr map[string][]labelRow
	var partial bool
	if !noCov {
		addrs := make([]string, 0, len(rows))
		for _, r := range rows {
			// codec.normalize, never ToLower: a base58 Tron Counterparty is case-sensitive,
			// and this key must match the labels map built in fetchLabels.
			addrs = append(addrs, codec.normalize(chainexec.AsStr(r["Counterparty"])))
		}
		var lerr error
		byAddr, partial, lerr = t.fetchLabels(ctx, ex, codec, t.labelChainsFor(req.chain), addrs)
		if lerr != nil {
			// A labels statement that cannot start (budget too tight) or overflows is a
			// budget stop, not a failure: keep the counterparty rows, omit the labels, and
			// mark the page Partial rather than failing the whole call.
			if isStopError(ctx, lerr) {
				byAddr, partial = nil, true
			} else {
				return nil, util.ProcessGeneralError(lerr)
			}
		}
	}

	if req.groupBy == "label_type" {
		tres := t.shapeLabelType(req, doc, byAddr)
		tres.Partial = partial
		tres.Cost = ex.Cost
		tres.TimingMS = time.Since(start).Milliseconds()
		if req.format == "json" {
			return tres, nil
		}
		return tools.TextResult{Text: tres.markdown()}, nil
	}

	res := shapeAddress(req, doc)
	t.attachLabels(req, &res, byAddr, noCov)
	res.Partial = partial
	// next_cursor from the LAST SQL ROW of a full page (never the last surfaced
	// row: a label filter the shaping applies can drop every row of a page, and
	// the walk must still advance). A short page is the last page — no cursor.
	if len(rows) == req.limit && len(rows) > 0 {
		last := rows[len(rows)-1]
		res.NextCursor = encodeCursor(cursorKey{
			RowNull: int(chainexec.AsInt(last["row_null"])),
			UsdRank: asFloat(last["Usd_Rank"]),
			Tsum:    chainexec.AsInt(last["Transfers_In"]) + chainexec.AsInt(last["Transfers_Out"]),
			Addr:    codec.normalize(chainexec.AsStr(last["Counterparty"])),
		}, bindHash(req))
	}
	res.Cost = ex.Cost
	res.TimingMS = time.Since(start).Milliseconds()
	if req.format == "json" {
		return res, nil
	}
	return tools.TextResult{Text: res.markdown()}, nil
}

// isStopError is true for an error that means the call ran out of its budget —
// the context deadline, or a ClickHouse rows/bytes/time/memory overflow — as
// opposed to a real failure. It is deliberately conservative: an error it does
// not recognise propagates as a failure (today's behaviour), so a stop is only
// ever turned into a Partial page when it is clearly one. The exact gateway
// wording for a budget stop is confirmed on a live hub, not offline.
func isStopError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	// A pre-statement budget refusal — no time left to start a statement
	// (chainexec.ErrNoTime, raised under a tight deadline) or the row budget already
	// spent (ErrBudget) — is a budget stop, not a failure: surface it as a Partial page.
	if errors.Is(err, chainexec.ErrNoTime) || errors.Is(err, chainexec.ErrBudget) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
		return true
	}
	s := err.Error()
	// CH error codes: 159 TIMEOUT_EXCEEDED, 160 TOO_SLOW, 158 TOO_MANY_ROWS,
	// 307 TOO_MANY_BYTES, 241 MEMORY_LIMIT_EXCEEDED, 395 a throwIf size guard (the
	// folded message carries SIZE_LIMIT_EXCEEDED so it surfaces as a narrow-it Partial,
	// not a 5xx).
	for _, needle := range []string{
		"Code: 159", "Code: 160", "Code: 158", "Code: 307", "Code: 241", "Code: 395",
		"TIMEOUT_EXCEEDED", "TOO_SLOW", "TOO_MANY_ROWS", "TOO_MANY_BYTES",
		"MEMORY_LIMIT_EXCEEDED", "max_execution_time", "max_rows_to_read", "SIZE_LIMIT_EXCEEDED",
	} {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

// partialHint is the narrowing suggestion on a budget stop. It names no cluster
// internals (it is shown to the end user), only the knobs that shrink the read.
const partialHint = "Stopped on the budget before finishing. Narrow it: a shorter window (after_time / before_time), a single token, or a higher min_usd, then try again."

// partialResult is the summary-only answer on a budget stop: the echoed request,
// Partial=1, the hint, no counterparties and no cursor, with the cost that was
// read before the stop. Format- and group_by-aware, like the success path.
func (t Tool) partialResult(req request, ex *chainexec.Exec, start time.Time) any {
	window := windowOut{AfterTime: sqlTimePlain(req.wStart), BeforeTime: sqlTimePlain(req.wEnd)}
	if req.groupBy == "label_type" {
		tr := typeResult{
			Chain:              req.chain,
			GroupBy:            "label_type",
			direction:          req.direction,
			summaryOnly:        true,
			Window:             window,
			AddressesRequested: req.requested,
			AddressesUsed:      len(req.addrs),
			AddressesInvalid:   req.invalid,
			IncludeInternal:    req.includeInternal,
			PickRule:           t.lm.PickRule(),
			Partial:            true,
			Hint:               partialHint,
			Cost:               ex.Cost,
			TimingMS:           time.Since(start).Milliseconds(),
		}
		if req.format == "json" {
			return tr
		}
		return tools.TextResult{Text: tr.markdown()}
	}
	res := result{
		Chain:              req.chain,
		GroupBy:            "address",
		direction:          req.direction,
		summaryOnly:        true,
		Window:             window,
		AddressesRequested: req.requested,
		AddressesUsed:      len(req.addrs),
		AddressesInvalid:   req.invalid,
		IncludeInternal:    req.includeInternal,
		MinUsd:             req.minUsd,
		PickRule:           t.lm.PickRule(),
		Partial:            true,
		Hint:               partialHint,
		Cost:               ex.Cost,
		TimingMS:           time.Since(start).Milliseconds(),
	}
	if req.format == "json" {
		return res
	}
	return tools.TextResult{Text: res.markdown()}
}

func (t Tool) parse(p map[string]any) (request, util.ToolboxError) {
	chain := strings.ToLower(strings.TrimSpace(chainexec.AsStr(p["chain"])))
	if chain == "" {
		return request{}, agentErr("chain is required")
	}
	codec, ok := codecFor(chain)
	if !ok {
		return request{}, agentErr("chain %q is not supported by this tool", chain)
	}
	if _, ok := t.stmts[chain]; !ok {
		return request{}, agentErr("chain %q is not available here (no statement configured)", chain)
	}
	if _, ok := t.chains[chain]; !ok {
		return request{}, agentErr("chain %q is not available here (no source configured)", chain)
	}
	req := request{chain: chain}

	raw := splitAddresses(chainexec.AsStr(p["addresses"]))
	req.requested = len(raw)
	seen := map[string]bool{}
	for _, a := range raw {
		if !codec.valid(a) {
			req.invalid = append(req.invalid, a)
			continue
		}
		n := codec.normalize(a)
		if seen[n] {
			continue
		}
		seen[n] = true
		if len(req.addrs) < maxAddresses {
			req.addrs = append(req.addrs, n)
		}
	}
	if len(req.addrs) == 0 {
		return request{}, agentErr("no valid %s address in addresses (%d invalid)", chain, len(req.invalid))
	}
	// A UTXO chain is served one address at a time: its pro-rata attribution is per
	// address, so a set is N statements merged in Go — not built yet, so a set of more
	// than one is refused here rather than silently answered for the first address.
	if _, utxo := codec.(utxoChain); utxo && len(req.addrs) > 1 {
		return request{}, agentErr("%s takes one address per call (a set is not supported on this chain yet); send the addresses one at a time", chain)
	}

	req.groupBy = strings.ToLower(strings.TrimSpace(chainexec.AsStr(p["group_by"])))
	if req.groupBy == "" {
		req.groupBy = "address"
	}
	switch req.groupBy {
	case "address", "label_type":
	default:
		return request{}, agentErr("group_by must be address or label_type")
	}

	req.direction = strings.ToLower(strings.TrimSpace(chainexec.AsStr(p["direction"])))
	if req.direction == "" {
		req.direction = "both"
	}
	switch req.direction {
	case "in", "out", "both":
	default:
		return request{}, agentErr("direction must be in, out or both")
	}

	before, hasBefore, err := parseTime(chainexec.AsStr(p["before_time"]))
	if err != nil {
		return request{}, agentErr("before_time: %v", err)
	}
	if !hasBefore {
		before = time.Now().UTC()
	}
	after, hasAfter, err := parseTime(chainexec.AsStr(p["after_time"]))
	if err != nil {
		return request{}, agentErr("after_time: %v", err)
	}
	if !hasAfter {
		// A UTXO chain's spends/receipts predate the 90-day default by years, and its
		// window is already bounded by max_txs (the newest N), so no after_time means
		// the whole history floored at genesis — not an empty last-90-days window.
		if uc, ok := codec.(utxoChain); ok {
			after = uc.genesisFloor()
		} else {
			after = before.AddDate(0, 0, -defaultDays)
		}
	}
	if !after.Before(before) {
		return request{}, agentErr("after_time must be before before_time")
	}
	// The requested window is used as given — never silently shortened (the
	// eth_flows_between 366-day cut, which AT1/AT9 need lifted).
	req.wStart, req.wEnd = after, before

	if v, ok := p["include_internal"]; ok && v != nil {
		bit := clampBit(chainexec.AsInt(v))
		// include_internal is EVM-only (there is no Transfer_Type to gate a nested
		// call on elsewhere); reject the meaningful value on a chain that lacks it,
		// keyed on the codec, not a chain-name compare. include_internal=0 is a no-op
		// and allowed so a cross-chain caller need not special-case it.
		if bit == 1 && !codec.supportsIncludeInternal() {
			return request{}, agentErr("include_internal is only supported on EVM chains")
		}
		req.includeInternal = bit
	} else {
		req.includeInternal = defaultIncludeInternal(chain)
	}

	if v, ok := p["include_zero_value"]; ok && v != nil {
		req.includeZero = clampBit(chainexec.AsInt(v))
	}

	if tok := strings.TrimSpace(chainexec.AsStr(p["token"])); tok != "" {
		key, ok := codec.tokenKey(tok)
		if !ok {
			return request{}, agentErr("token must be %s %s token id", indefiniteArticle(chain), chain)
		}
		req.token = key
	}

	req.labelTypes, err = parseLabelTypes(chainexec.AsStr(p["label_type"]))
	if err != nil {
		return request{}, agentErr("label_type: %v", err)
	}
	req.excludeLabelTypes, err = parseLabelTypes(chainexec.AsStr(p["exclude_label_type"]))
	if err != nil {
		return request{}, agentErr("exclude_label_type: %v", err)
	}
	// A never-pick type is an attribute, never a primary label, so filtering on it
	// would match (or exclude) nothing — reject it so the caller is not silently
	// confused; Pick_Rule names the primary types to filter on.
	for _, lt := range append(append([]string{}, req.labelTypes...), req.excludeLabelTypes...) {
		if t.lm.neverPick[lt] {
			return request{}, agentErr("label type %q is an attribute (never a primary label); filter on a primary type — see Pick_Rule", lt)
		}
	}

	req.minUsd = asFloat(p["min_usd"])
	if req.minUsd < 0 || math.IsNaN(req.minUsd) || math.IsInf(req.minUsd, 0) {
		return request{}, agentErr("min_usd must be a non-negative number")
	}

	req.limit = defaultLimit
	if v, ok := p["limit"]; ok && v != nil {
		req.limit = int(chainexec.AsInt(v))
	}
	if req.limit < 1 {
		req.limit = 1
	}
	if req.limit > maxLimit {
		req.limit = maxLimit
	}

	// max_txs bounds the UTXO per-side window (newest spends / receipts). Clamped to
	// [1, maxMaxTxs] in Go; the statement's least(greatest(...)) is belt-and-braces.
	// It changes which transfers are read, so bindHash includes it (cursor safety).
	req.maxTxs = defaultMaxTxs
	if v, ok := p["max_txs"]; ok && v != nil {
		req.maxTxs = int(chainexec.AsInt(v))
	}
	if req.maxTxs < 1 {
		req.maxTxs = 1
	}
	if req.maxTxs > maxMaxTxs {
		req.maxTxs = maxMaxTxs
	}

	req.format = strings.ToLower(strings.TrimSpace(chainexec.AsStr(p["format"])))
	if req.format == "" {
		req.format = "markdown"
	}
	if req.format != "markdown" && req.format != "json" {
		return request{}, agentErr("format must be markdown or json")
	}

	// The cursor decodes against this request's bind hash, so it must come last,
	// after the window and every filter are set. group_by=label_type is top-K +
	// below_cutoff with no deep paging, so a cursor there is refused.
	req.cursor = strings.TrimSpace(chainexec.AsStr(p["cursor"]))
	if req.cursor != "" {
		if req.groupBy != "address" {
			return request{}, agentErr("cursor is only supported for group_by=address")
		}
		k, derr := decodeCursor(req.cursor, bindHash(req), codec)
		if derr != nil {
			return request{}, agentErr("cursor: %v", derr)
		}
		req.cur = &k
	}
	return req, nil
}

var labelTypeRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// parseLabelTypes splits a comma list of label types, lower-cases and validates
// each; the values are carried into the request and used by the output shaping
// to keep or drop counterparties, never put into SQL.
func parseLabelTypes(s string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		t := strings.ToLower(strings.TrimSpace(part))
		if t == "" {
			continue
		}
		if !labelTypeRe.MatchString(t) {
			return nil, fmt.Errorf("not a label type: %q", t)
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out, nil
}

// legacyClusterCodec is implemented by a codec whose transfer cluster runs an old
// ClickHouse (CH 20.8) that rejects short_circuit_function_evaluation. utxoCodec is
// legacy via utxoChain; solanaCodec declares it here (it is account-based, not UTXO).
type legacyClusterCodec interface{ legacyCluster() bool }

// isLegacyCluster reports whether a chain's transfer cluster is old ClickHouse (CH
// 20.8): the UTXO clusters (utxoChain) and Solana (legacyClusterCodec). The engine
// omits short_circuit_function_evaluation for these — the setting is unknown on 20.8.
func isLegacyCluster(c chainCodec) bool {
	if _, ok := c.(utxoChain); ok {
		return true
	}
	if lc, ok := c.(legacyClusterCodec); ok {
		return lc.legacyCluster()
	}
	return false
}

// settingsClause is the SETTINGS the engine appends to every statement: the row
// budget (throw, never a short read), the per-statement deadline, and — on the
// account chains — forced short-circuit so a gated price lookup does not run on
// every bucket. legacy=true (the UTXO clusters and Solana, an older ClickHouse)
// omits short_circuit_function_evaluation, a setting that engine does not know (and
// that those statements do not need: no gated price lookup).
func settingsClause(maxRows int64, maxSeconds int, legacy bool) string {
	shortCircuit := ", short_circuit_function_evaluation = 'force_enable'"
	if legacy {
		shortCircuit = ""
	}
	return fmt.Sprintf("\nSETTINGS max_rows_to_read = %d, read_overflow_mode = 'throw', max_execution_time = %d%s",
		maxRows, maxSeconds, shortCircuit)
}

func splitAddresses(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == '|' || r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
}

func clampBit(n int64) int {
	if n != 0 {
		return 1
	}
	return 0
}

// defaultIncludeInternal is the transfer family's default: 1 on Arc (most USDC
// moves through contract code there), 0 elsewhere.
func defaultIncludeInternal(chain string) int {
	if chain == "arc" {
		return 1
	}
	return 0
}

var timeLayouts = []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02"}

// parseTime reads a UTC instant from a parameter; ("", false, nil) when empty.
func parseTime(s string) (time.Time, bool, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false, nil
	}
	if unix, err := strconv.ParseInt(s, 10, 64); err == nil && len(s) == 10 {
		return time.Unix(unix, 0).UTC(), true, nil
	}
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), true, nil
		}
	}
	return time.Time{}, false, fmt.Errorf("not a time: %q (use YYYY-MM-DD, an RFC3339 timestamp or 10-digit unix seconds)", s)
}

func sqlTime(t time.Time) string {
	return fmt.Sprintf("toDateTime('%s','UTC')", t.UTC().Format("2006-01-02 15:04:05"))
}

func sqlTimePlain(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05")
}

func formatFloat(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// emptyTime turns ClickHouse's zero DateTime into "".
func emptyTime(s string) string {
	if s == "" || strings.HasPrefix(s, "1970-01-01") {
		return ""
	}
	return s
}

func asFloatPtr(v any) *float64 {
	switch x := v.(type) {
	case nil:
		return nil
	case float64:
		return &x
	case float32:
		f := float64(x)
		return &f
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return nil
		}
		return &f
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil
		}
		return &f
	}
	return nil
}

func asFloat(v any) float64 {
	if p := asFloatPtr(v); p != nil {
		return *p
	}
	return 0
}
