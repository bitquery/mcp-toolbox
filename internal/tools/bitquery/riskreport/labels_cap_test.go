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

package riskreport

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/googleapis/mcp-toolbox/internal/sources"
	"github.com/googleapis/mcp-toolbox/internal/util"
	"github.com/googleapis/mcp-toolbox/internal/util/parameters"
)

// cappedLabels is a labels source that limits its answer the way the server
// does: max_result_rows and result_overflow_mode from the statement, or else
// the profile's 10,000 rows with 'break' (measured 2026-09-16), which ends the
// answer at the first block boundary past the limit, 65,409 rows, with no error.
type cappedLabels struct {
	perAddress int                         // label rows of every address
	extra      map[string][]map[string]any // more rows of one address
	heavy      map[string]int              // rows of one address instead of perAddress
	always     bool                        // refuse every statement
	statements []string
}

var (
	labelAddrRe     = regexp.MustCompile(`'(T[1-9A-HJ-NP-Za-km-z]{33})'`)
	labelResultRe   = regexp.MustCompile(`max_result_rows = ([0-9]+)`)
	labelOverflowRe = regexp.MustCompile(`result_overflow_mode = '([a-z]+)'`)
)

const (
	profileResultRows = 10_000
	resultBlockRows   = 65_409
)

func (f *cappedLabels) SourceType() string             { return "clickhouse" }
func (f *cappedLabels) ToConfig() sources.SourceConfig { return nil }

func (f *cappedLabels) RunSQL(ctx context.Context, s string, _ parameters.ParamValues) (any, error) {
	f.statements = append(f.statements, s)
	limit, mode := profileResultRows, "break"
	if m := labelResultRe.FindStringSubmatch(s); m != nil {
		limit, _ = strconv.Atoi(m[1])
	}
	if m := labelOverflowRe.FindStringSubmatch(s); m != nil {
		mode = m[1]
	}
	var addrs []string
	for _, m := range labelAddrRe.FindAllStringSubmatch(s, -1) {
		addrs = append(addrs, m[1])
	}
	slices.Sort(addrs) // ORDER BY address
	rowsOf := func(a string) int {
		if h, ok := f.heavy[a]; ok {
			return h
		}
		return f.perAddress
	}
	total := 0
	for _, a := range addrs {
		total += rowsOf(a) + len(f.extra[a])
	}
	if f.always || (total > limit && mode == "throw") {
		return nil, resultOverflow(ctx, limit, total)
	}
	out := []any{}
	for _, a := range addrs {
		for i := range rowsOf(a) {
			out = append(out, map[string]any{"address": a, "label_type": "contract", "label_value": fmt.Sprintf("v%d", i), "source": "vendor-x", "recorded_at": "2026-01-01 00:00:00"})
		}
		for _, r := range f.extra[a] {
			r["address"] = a
			out = append(out, r)
		}
	}
	if len(out) > limit {
		out = out[:min(len(out), max(limit, resultBlockRows))]
	}
	return out, nil
}

// resultOverflow is the server's refusal of an answer over its result limit, as
// the labels source returns it.
func resultOverflow(ctx context.Context, limit, rows int) error {
	return fmt.Errorf("unable to execute query: %w", util.BitqueryDatabaseFailure(ctx, "labels-src",
		fmt.Errorf("clickhouse [execute]:: 500 code: Code: 396. DB::Exception: Limit for result exceeded, max rows: %d, current rows: %d. (TOO_MANY_ROWS_OR_BYTES) (version 25.9.4.58 (official build))", limit, rows)))
}

var sanctionedRow = map[string]any{"label_type": "sanctioned-entity", "label_value": "sanctioned-xinbi-guarantee", "source": "ofac", "recorded_at": "2026-05-01 00:00:00"}

func labelStatementCosts(ex *executor) (whole, failed int) {
	for _, d := range ex.Cost.Detail {
		switch d.Name {
		case "labels":
			whole++
		case "labels (failed)":
			failed++
		}
	}
	return whole, failed
}

// A batch whose labels are more rows than the server returns is never read cut:
// 2,000 addresses of 40 rows each are 80,000 rows, and the sanctioned one is
// last. Before, the profile's 'break' ended the answer after 65,409 rows and the
// sanctions label was gone with no error.
func TestLabelRowsAnswerIsNeverCut(t *testing.T) {
	addrs := tronAddrs(2000)
	last := slices.Max(addrs)
	src := &cappedLabels{perAddress: 40, extra: map[string][]map[string]any{last: {sanctionedRow}}}
	ex := newExecutor(&fakeChain{}, src, withDefaults(Thresholds{}))
	got, err := ex.labelRows(context.Background(), "tron", addrs)
	if err != nil {
		t.Fatalf("labelRows: %v", err)
	}
	sanctioned := false
	for _, r := range got[last] {
		sanctioned = sanctioned || r.Source == "ofac"
	}
	if !sanctioned {
		t.Errorf("the sanctions label of the last address was lost: %d rows of it read", len(got[last]))
	}
	rows := 0
	for _, r := range got {
		rows += len(r)
	}
	if rows != 80_001 || len(got) != 2000 {
		t.Errorf("%d rows of %d addresses, want 80001 of 2000", rows, len(got))
	}
	// The cost of one split: the refused statement and its two halves.
	whole, failed := labelStatementCosts(ex)
	if len(src.statements) != 3 || ex.Cost.Statements != 3 || whole != 2 || failed != 1 {
		t.Errorf("statements sent %d, counted %d (%d whole, %d failed), want 3, 3 (2, 1)", len(src.statements), ex.Cost.Statements, whole, failed)
	}
}

// What the profile's limit used to hold back is read whole in one statement.
func TestLabelRowsOrdinaryBatchIsOneStatement(t *testing.T) {
	for _, n := range []int{1, 5, 20} {
		src := &cappedLabels{perAddress: n}
		ex := newExecutor(&fakeChain{}, src, withDefaults(Thresholds{}))
		got, err := ex.labelRows(context.Background(), "tron", tronAddrs(2000))
		if err != nil {
			t.Fatalf("labelRows: %v", err)
		}
		if len(got) != 2000 || len(src.statements) != 1 || ex.Cost.Statements != 1 {
			t.Errorf("%d rows per address: %d addresses, %d statements, want 2000 in 1", n, len(got), len(src.statements))
		}
	}
}

// Every label statement carries its own result cap and refuses to be cut,
// whatever the server's profile says.
func TestLabelsStatementThrowsOnOverflow(t *testing.T) {
	s := labelsStatement("tron", tronAddrs(3), 1000, 10)
	if m := labelResultRe.FindStringSubmatch(s); m == nil {
		t.Errorf("no max_result_rows:\n%s", s)
	} else if n, _ := strconv.Atoi(m[1]); n < profileResultRows || n >= resultBlockRows {
		// Below one block of the answer, a refusal comes before the first block.
		t.Errorf("max_result_rows = %d, want at least %d and under %d", n, profileResultRows, resultBlockRows)
	}
	if m := labelOverflowRe.FindStringSubmatch(s); m == nil || m[1] != "throw" {
		t.Errorf("result_overflow_mode is not throw:\n%s", s)
	}
}

// A source that refuses every statement ends in an error, not a loop: a batch is
// only ever split into smaller ones, and a report splits a bounded number of
// times.
func TestLabelRowsRefusalDoesNotLoop(t *testing.T) {
	for _, n := range []int{1, 2, 2000, 6000} {
		src := &cappedLabels{always: true}
		ex := newExecutor(&fakeChain{}, src, withDefaults(Thresholds{}))
		_, err := ex.labelRows(context.Background(), "tron", tronAddrs(n))
		var db *util.BitqueryDatabaseError
		if err == nil || !errors.As(err, &db) || db.Code() != 396 {
			t.Fatalf("%d addresses: err = %v, want the server's refusal", n, err)
		}
		if len(src.statements) > 9 {
			t.Errorf("%d addresses: %d statements, want at most 9", n, len(src.statements))
		}
		if ex.Cost.Statements != len(src.statements) {
			t.Errorf("%d addresses: %d statements sent, %d counted", n, len(src.statements), ex.Cost.Statements)
		}
	}
}

// Splits are bounded over the whole report too: half of the addresses alone
// carry more than one statement may return in pairs.
func TestLabelRowsSplitsAreBoundedPerReport(t *testing.T) {
	src := &cappedLabels{perAddress: 40_000}
	ex := newExecutor(&fakeChain{}, src, withDefaults(Thresholds{}))
	if _, err := ex.labelRows(context.Background(), "tron", tronAddrs(64)); err == nil {
		t.Error("labels past the bound were returned without an error")
	}
	if len(src.statements) > 17 {
		t.Errorf("%d statements, want at most 17 (one, and two for each of 8 splits)", len(src.statements))
	}
}

// One address with more labels than a statement may return is refused, not cut.
func TestLabelRowsOneAddressOverTheCapIsRefused(t *testing.T) {
	addrs := tronAddrs(4)
	src := &cappedLabels{perAddress: 1, heavy: map[string]int{addrs[2]: 70_000}}
	ex := newExecutor(&fakeChain{}, src, withDefaults(Thresholds{}))
	got, err := ex.labelRows(context.Background(), "tron", addrs)
	if err == nil {
		t.Fatalf("an address of 70,000 label rows was read without an error: %d rows", len(got[addrs[2]]))
	}
	if len(src.statements) > 5 {
		t.Errorf("%d statements for 4 addresses", len(src.statements))
	}
}

// The report does not answer on cut labels: a refusal that cannot be split away
// fails the call.
func TestReportRefusesOnUnreadableLabels(t *testing.T) {
	chain := &fakeChain{
		assets: []map[string]any{usdtAssetRow("1000000000", "0", 1, 0)},
		edges:  []map[string]any{edgeRow("in", plainSender, "1000000000", "1000000000", "1000000000", 1, [4]string{"1", "1", "1000000000", "1000000000"}, "aa")},
	}
	tool := newTestTool(t, chain, &fakeLabels{})
	src := &cappedLabels{heavy: map[string]int{plainSender: 70_000}}
	tool.labels = src
	res, err := tool.Invoke(context.Background(), chain, mustParams(t, tool, map[string]any{"chain": "tron", "address": at5Target}), "")
	if err == nil {
		t.Fatalf("a report was returned on cut labels: %v", decode(t, res)["score"])
	}
	for _, leak := range []string{"directory", "SETTINGS", "version 25"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("the error carries %q: %v", leak, err)
		}
	}
}

// hop2Refused answers labels until a statement names the address.
type hop2Refused struct {
	*fakeLabels
	addr string
}

func (f *hop2Refused) RunSQL(ctx context.Context, s string, p parameters.ParamValues) (any, error) {
	if strings.Contains(s, "'"+f.addr+"'") {
		return nil, resultOverflow(ctx, 1, 2)
	}
	return f.fakeLabels.RunSQL(ctx, s, p)
}

// Deeper in the search the same refusal stops it, as the deadline does: the
// branches whose labels were not read are cut budget and the report is not
// complete. Only whole label reads are used.
func TestSearchStopsOnUnreadableLabels(t *testing.T) {
	g := newGraph(t)
	tool := newTestTool(t, g.chain, g.labels)
	tool.labels = &hop2Refused{fakeLabels: g.labels, addr: g.n}
	res, err := tool.Invoke(context.Background(), g.chain, mustParams(t, tool, map[string]any{"chain": "tron", "address": g.target, "view": "all", "max_hops": 3}), "")
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	out := decode(t, res)
	if out["params"].(map[string]any)["complete"] != false {
		t.Errorf("complete = %v, want false", out["params"].(map[string]any)["complete"])
	}
	by := out["unattributed_by_cut"].(map[string]any)
	if v := by["received"].(map[string]any)["budget"]; !nonZeroAmount(v.(string)) {
		t.Errorf("received cut budget = %v, want the branches whose labels were not read", v)
	}
}

// labelRows leaves out an address that is not of the chain's form, so a label
// could be missed without a word. None gets that far: every address of a report
// is checked where it enters it, and one that fails the check fails the report
// (Tron, Ethereum) or is the target's own unattributed amount (Bitcoin).
func TestNoAddressReachesTheLabelsUnchecked(t *testing.T) {
	const bad = "T000OIl-not-an-address"
	run := func(asset, other []map[string]any) error {
		chain := &fakeChain{assets: []map[string]any{usdtAssetRow("1000000000", "0", 1, 0)}, edges: asset, other: other}
		tool := newTestTool(t, chain, &fakeLabels{})
		_, err := tool.Invoke(context.Background(), chain, mustParams(t, tool, map[string]any{"chain": "tron", "address": at5Target}), "")
		return err
	}
	runEth := func(asset, other []map[string]any) error {
		eth := &fakeEthChain{price: "2500", assets: []map[string]any{ethNativeAssetRow(oneETH, "0", 1, 0)}, edges: asset, other: other}
		tool := newEthPickTool(t, eth)
		_, err := tool.Invoke(context.Background(), eth, mustParams(t, tool, map[string]any{"chain": "ethereum", "address": ethTarget, "asset": "ETH"}), "")
		return err
	}
	row := func(addr string) []map[string]any {
		return []map[string]any{edgeRow("in", addr, "1000", "1000", "1000", 1, [4]string{"1", "1", "1000", "1000"}, "aa")}
	}
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"tron, report asset", run(row(bad), nil), "not a Tron address"},
		{"tron, other assets", run(nil, row(bad)), "not a Tron address"},
		{"ethereum, report asset", runEth(row(bad), nil), "not an Ethereum address"},
		{"ethereum, other assets", runEth(nil, row(bad)), "not an Ethereum address"},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, c.err, c.want)
		}
	}
	// The addresses of the search beyond hop 1 come from the history statement.
	g := newGraph(t)
	g.chain.transfers = append(g.chain.transfers, fakeTransfer{from: bad, to: g.a, raw: "1000000", block: 5, time: at2Time(at2FirstBlock).Format(time.DateTime), tx: "ee"})
	tool := newTestTool(t, g.chain, g.labels)
	if _, err := tool.Invoke(context.Background(), g.chain, mustParams(t, tool, map[string]any{"chain": "tron", "address": g.target, "view": "all", "max_hops": 3}), ""); err == nil || !strings.Contains(err.Error(), "not a Tron address") {
		t.Errorf("search: err = %v", err)
	}
	// Bitcoin: a part without a standard address is never a counterparty.
	parts := []btcPart{{addr: bad, val: big.NewInt(60)}, {addr: btcTarget, val: big.NewInt(40)}}
	for name, alloc := range map[string]map[string]*big.Int{"receipt": attributeReceipt(big.NewInt(100), parts), "spend": attributeSpend(big.NewInt(100), big.NewInt(100), parts)} {
		if len(alloc) != 2 || alloc[btcSkipKey].Int64() != 60 || alloc[btcTarget].Int64() != 40 {
			t.Errorf("bitcoin %s: %v", name, alloc)
		}
	}
}
