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

// sanctionsLists: the published sanctions address lists as a method input of
// their own. A JSON data file holds them; it is read when the tool is
// initialized, at start-up and on each configuration reload.
//
// A listed address counts as one label row of a sanctions-list source typed
// Sanctions, whatever the labels source holds. The row (withRow) joins the
// address's label rows before they are classified, so everything that reads
// labels treats it as it treats an ofac row: the attribution, the direct floor,
// the flags, the same-entity rule and the search, at every hop. It does not go
// through the label map (a list's text is a name, not a label value), and the
// exchange guard never touches a direct sanctions type. A listed reported address
// gets a flag about itself and a term of the score (selfFlag), as one with a label
// of a sanctions-list source does. What this file adds to a finished report is
// detail: the lists a flag rests on (annotate) and the identity of the data
// (describe).
//
// A report never runs without the lists once the key is set. A mistake in the
// block is a start-up error; a defect of the data file, whatever it is, leaves
// the tool loaded, logged and refusing every call (failed), so that it cannot
// stop the rest of the server.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/googleapis/mcp-toolbox/internal/util"
)

// SanctionsListsConfig is the sanctionsLists block.
type SanctionsListsConfig struct {
	// File is the data file's path, absolute or relative to the working
	// directory of the process, as the server's other file inputs are.
	File string `yaml:"file"`
}

const (
	// sanctionsListType and sanctionsListClass are the entity type and the source
	// class of a list's row.
	sanctionsListType  = "Sanctions"
	sanctionsListClass = "sanctions-list"
	// sanctionsListsRefusal is the answer to every call while the data file is
	// unusable. It reaches the caller, as every refusal of this tool does (an agent
	// error, so one unusable file does not read as a failing server); the reason
	// and the path are in the log.
	sanctionsListsRefusal = "the risk report is not available: the sanctions lists it is matched against could not be loaded, and a report without them is not given"
	// selfNote says what the flag about the reported address itself does.
	selfNote = "the reported address itself is on the list; its own listing sets own_listing in the score and is not part of the direct floor or the attribution, which cover the funds it received and sent"
	// selfLabelNote and selfOtherLabelNote say it of a flag that rests on a label of
	// the address, of a sanctions-list source and of any other.
	selfLabelNote      = "the reported address itself carries this label of a sanctions list; it sets own_listing in the score and is not part of the direct floor or the attribution, which cover the funds it received and sent"
	selfOtherLabelNote = "the reported address itself carries this label; it is not part of the score, the direct floor or the attribution, which cover the funds it received and sent"
	// selfDirection is the direction of that flag.
	selfDirection = "self"
	// maxListsBytes bounds how much of a wrongly configured path is read.
	maxListsBytes = 32 << 20
	// listedFirstMax is the most listed addresses a counterparty statement names.
	// It keeps the text under 200,000 bytes, for ClickHouse's default
	// max_query_size of 262,144; the servers' own value was not read.
	listedFirstMax = 2000
	// markdownListCap bounds the list matches printed one by one.
	markdownListCap = 10
)

// The data file.
type (
	listsFile struct {
		Lists []listFile `json:"lists"`
	}
	listFile struct {
		Name      string        `json:"name"`
		AsOf      string        `json:"as_of"`
		Addresses []listAddrRow `json:"addresses"`
	}
	listAddrRow struct {
		Chain        string `json:"chain"`
		Address      string `json:"address"`
		Entity       string `json:"entity"`
		DesignatedOn string `json:"designated_on"`
	}
)

// listMatch is one list that names an address, as a flag prints it.
type listMatch struct {
	List         string `json:"list"`
	AsOf         string `json:"as_of"`
	Entity       string `json:"entity,omitempty"`
	DesignatedOn string `json:"designated_on,omitempty"`
	// Timing places the counterparty's transfers against DesignatedOn: before,
	// spans or on_or_after (see designationTiming).
	Timing string `json:"transfers_vs_designation,omitempty"`
}

// sanctionsListsOut identifies the lists a report was matched against.
type sanctionsListsOut struct {
	// SHA256 is the data file's, so two reports on different data differ.
	SHA256 string             `json:"sha256"`
	Lists  []sanctionsListOut `json:"lists"`
}

type sanctionsListOut struct {
	List      string         `json:"list"`
	AsOf      string         `json:"as_of"`
	Addresses map[string]int `json:"addresses"` // distinct, by chain
}

// sanctionsLists is the loaded file. A nil one (no key) matches nothing and
// prints nothing.
type sanctionsLists struct {
	path   string
	out    sanctionsListsOut
	byAddr map[string][]listMatch // chain + address -> a match per list, in file order
	addrs  map[string][]string    // chain -> its listed addresses, in order
	// err is why the file could not be used.
	err error
}

// failed reports whether the key is set and its data file is unusable.
func (l *sanctionsLists) failed() bool { return l != nil && l.err != nil }

// compileSanctionsLists checks the sanctionsLists block and reads its data file;
// nil when the block is absent. An error is a mistake in the block; what is wrong
// with the file is kept in the result.
func (m *method) compileSanctionsLists(c *SanctionsListsConfig) (*sanctionsLists, error) {
	if c == nil {
		return nil, nil
	}
	if c.File == "" {
		return nil, fmt.Errorf("sanctionsLists.file is required")
	}
	if !slices.Contains(m.th.DirectSanctionsTypes, sanctionsListType) {
		return nil, fmt.Errorf("sanctionsLists needs %q in thresholds.direct_sanctions_types", sanctionsListType)
	}
	// Every YAML file of a configuration folder is parsed as configuration.
	if ext := strings.ToLower(filepath.Ext(c.File)); ext == ".yaml" || ext == ".yml" {
		return nil, fmt.Errorf("sanctionsLists.file %s: a YAML file would be read as configuration; use .json", c.File)
	}
	// The log names the path that was tried, not the one that was written.
	path, err := filepath.Abs(c.File)
	if err != nil {
		return &sanctionsLists{path: c.File, err: err}, nil
	}
	data, err := readListsFile(path)
	var l *sanctionsLists
	if err == nil {
		l, err = parseSanctionsLists(data)
	}
	if err != nil {
		// The path is printed beside the reason.
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return &sanctionsLists{path: path, err: err}, nil
	}
	l.path = path
	return l, nil
}

func readListsFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxListsBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxListsBytes {
		return nil, fmt.Errorf("larger than %d bytes", maxListsBytes)
	}
	return data, nil
}

// parseSanctionsLists checks and indexes a data file.
func parseSanctionsLists(data []byte) (*sanctionsLists, error) {
	f, err := decodeListsFile(data)
	if err != nil {
		return nil, err
	}
	if len(f.Lists) == 0 {
		return nil, fmt.Errorf("the file holds no list")
	}
	sum := sha256.Sum256(data)
	l := &sanctionsLists{out: sanctionsListsOut{SHA256: hex.EncodeToString(sum[:])}, byAddr: map[string][]listMatch{}, addrs: map[string][]string{}}
	names := map[string]bool{}
	for i, lf := range f.Lists {
		if err := checkListText("name", lf.Name, true); err != nil {
			return nil, fmt.Errorf("list %d: %w", i+1, err)
		}
		if key := strings.ToLower(lf.Name); names[key] {
			return nil, fmt.Errorf("list %q is listed twice", lf.Name)
		} else {
			names[key] = true
		}
		asOf, err := time.Parse(time.DateOnly, lf.AsOf)
		if err != nil {
			return nil, fmt.Errorf("list %q: as_of %q is not a date (YYYY-MM-DD)", lf.Name, lf.AsOf)
		}
		if len(lf.Addresses) == 0 {
			return nil, fmt.Errorf("list %q: the list holds no address", lf.Name)
		}
		lo := sanctionsListOut{List: lf.Name, AsOf: lf.AsOf, Addresses: map[string]int{}}
		seen := map[string]listMatch{}
		for j, r := range lf.Addresses {
			key, lm, err := readListRow(lf, asOf, r)
			if err != nil {
				return nil, fmt.Errorf("list %q: address %d (%q): %w", lf.Name, j+1, r.Address, err)
			}
			if prev, dup := seen[key]; dup {
				// One address under several tickers is one entry; two different
				// entries of one list are a question only its editor can answer.
				if prev != lm {
					return nil, fmt.Errorf("list %q: address %d (%q): listed twice with conflicting entries (entity %q, designated_on %q and entity %q, designated_on %q)",
						lf.Name, j+1, r.Address, prev.Entity, prev.DesignatedOn, lm.Entity, lm.DesignatedOn)
				}
				continue
			}
			seen[key] = lm
			l.byAddr[key] = append(l.byAddr[key], lm)
			lo.Addresses[r.Chain]++
		}
		l.out.Lists = append(l.out.Lists, lo)
	}
	for key := range l.byAddr {
		chain, addr, _ := strings.Cut(key, listKeySep)
		l.addrs[chain] = append(l.addrs[chain], addr)
	}
	for _, as := range l.addrs {
		slices.Sort(as)
	}
	return l, nil
}

func readListRow(lf listFile, asOf time.Time, r listAddrRow) (string, listMatch, error) {
	addr, err := listAddress(r.Chain, r.Address)
	if err != nil {
		return "", listMatch{}, err
	}
	if err := checkListText("entity", r.Entity, false); err != nil {
		return "", listMatch{}, err
	}
	if r.DesignatedOn != "" {
		d, err := time.Parse(time.DateOnly, r.DesignatedOn)
		if err != nil {
			return "", listMatch{}, fmt.Errorf("designated_on %q is not a date (YYYY-MM-DD)", r.DesignatedOn)
		}
		if d.After(asOf) {
			return "", listMatch{}, fmt.Errorf("designated_on %s is later than as_of %s", r.DesignatedOn, lf.AsOf)
		}
	}
	return listKey(r.Chain, addr), listMatch{List: lf.Name, AsOf: lf.AsOf, Entity: r.Entity, DesignatedOn: r.DesignatedOn}, nil
}

// decodeListsFile reads the JSON strictly: encoding/json would replace invalid
// UTF-8, ignore what follows the document, and keep only the last of two equal
// keys, each without a word.
func decodeListsFile(data []byte) (listsFile, error) {
	var f listsFile
	if len(bytes.TrimSpace(data)) == 0 {
		return f, fmt.Errorf("the file is empty")
	}
	if !utf8.Valid(data) {
		return f, fmt.Errorf("the file is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return f, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return f, fmt.Errorf("text after the document")
	}
	return f, refuseRepeatedKeys(json.NewDecoder(bytes.NewReader(data)))
}

// refuseRepeatedKeys walks one JSON value. encoding/json matches a key to a
// field whatever its case, so keys are compared that way.
func refuseRepeatedKeys(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	open, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		if open == '{' {
			k, err := dec.Token()
			if err != nil {
				return err
			}
			key := strings.ToLower(fmt.Sprint(k))
			if seen[key] {
				return fmt.Errorf("key %q is given twice in one object", key)
			}
			seen[key] = true
		}
		if err := refuseRepeatedKeys(dec); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

// checkListText holds a printed text to one line of readable characters.
func checkListText(what, s string, required bool) error {
	switch {
	case s == "" && required:
		return fmt.Errorf("%s is required", what)
	case strings.TrimSpace(s) != s:
		return fmt.Errorf("%s %q has spaces around it", what, s)
	case strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsGraphic(r) }):
		return fmt.Errorf("%s %q must be one line of printable characters", what, s)
	}
	return nil
}

const listKeySep = "\x00"

func listKey(chain, addr string) string { return chain + listKeySep + addr }

// listAddress checks an address of a list and returns the form the report
// meets it in: Tron base58 as written; Ethereum in lower case; Bitcoin base58 as
// written and bech32 in lower case (it has no case of its own, and a list may
// print it in capitals). A checksum that does not hold is an error: a mistyped
// address would never match. An Ethereum address's capitals are not checked.
func listAddress(chain, addr string) (string, error) {
	switch chain {
	case "tron":
		if !tronAddressRe.MatchString(addr) {
			return "", fmt.Errorf("not a Tron address (T followed by 33 base58 characters)")
		}
		if v, ok := base58Check(addr); !ok || v != 0x41 {
			return "", fmt.Errorf("the Tron address fails its checksum")
		}
		return addr, nil
	case "ethereum":
		if !ethAddressRe.MatchString(addr) {
			return "", fmt.Errorf("not an Ethereum address (0x followed by 40 hex characters)")
		}
		return strings.ToLower(addr), nil
	case "bitcoin":
		low := strings.ToLower(addr)
		if !strings.HasPrefix(low, "bc1") {
			if !bitcoinAddressRe.MatchString(addr) || strings.HasPrefix(addr, "tb1") {
				return "", fmt.Errorf("not a Bitcoin address (1..., 3... or bc1...)")
			}
			if v, ok := base58Check(addr); !ok || (v != 0x00 && v != 0x05) {
				return "", fmt.Errorf("the Bitcoin address fails its checksum")
			}
			return addr, nil
		}
		if addr != low && addr != strings.ToUpper(addr) {
			return "", fmt.Errorf("a bc1 address is written in one case")
		}
		if !bitcoinAddressRe.MatchString(low) {
			return "", fmt.Errorf("not a Bitcoin address (1..., 3... or bc1...)")
		}
		if !segwitValid(low) {
			return "", fmt.Errorf("the Bitcoin address fails its checksum")
		}
		return low, nil
	}
	return "", fmt.Errorf("chain %q is not supported (supported: %v)", chain, supportedChains)
}

const base58Digits = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// base58Check decodes a 25-byte base58check address and returns its version
// byte; false when the length or the checksum does not hold.
func base58Check(s string) (byte, bool) {
	n, zeros := new(big.Int), 0
	for i := 0; i < len(s); i++ {
		d := strings.IndexByte(base58Digits, s[i])
		if d < 0 {
			return 0, false
		}
		if d == 0 && i == zeros {
			zeros++
		}
		n.Add(n.Mul(n, big.NewInt(58)), big.NewInt(int64(d)))
	}
	raw := append(make([]byte, zeros), n.Bytes()...)
	if len(raw) != 25 {
		return 0, false
	}
	h := sha256.Sum256(raw[:21])
	h = sha256.Sum256(h[:])
	return raw[0], bytes.Equal(h[:4], raw[21:])
}

const bech32Digits = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"

// segwitValid checks a lower-case bc1 address: the checksum its witness version
// asks for (BIP-173 for version 0, BIP-350 above) and a version 0 program's
// length (20 or 32 bytes).
func segwitValid(addr string) bool {
	data := addr[len("bc1"):]
	sum := uint32(1)
	step := func(v byte) {
		top := sum >> 25
		sum = (sum&0x1ffffff)<<5 ^ uint32(v)
		for i, g := range [5]uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3} {
			if top>>i&1 == 1 {
				sum ^= g
			}
		}
	}
	for _, v := range [5]byte{3, 3, 0, 2, 3} { // "bc", expanded
		step(v)
	}
	for i := 0; i < len(data); i++ {
		step(byte(strings.IndexByte(bech32Digits, data[i])))
	}
	switch version := strings.IndexByte(bech32Digits, data[0]); {
	case version == 0:
		return sum == 1 && (len(addr) == 42 || len(addr) == 62)
	case version <= 16:
		return sum == 0x2bc830a3
	}
	return false
}

// match returns the lists that name an address, in file order.
func (l *sanctionsLists) match(chain, addr string) []listMatch {
	if l == nil {
		return nil
	}
	if chain == "ethereum" {
		addr = strings.ToLower(addr)
	}
	return l.byAddr[listKey(chain, addr)]
}

// log records what was loaded and from where, or why nothing was, for whoever
// operates the server.
func (l *sanctionsLists) log(ctx context.Context, tool string) {
	if l == nil {
		return
	}
	logger, err := util.LoggerFromContext(ctx)
	if err != nil {
		return
	}
	if l.err != nil {
		logger.ErrorContext(ctx, fmt.Sprintf("tool %q: the sanctions lists could not be loaded from %q: %v; every call of the tool is refused until a configuration reload or a restart reads a good file", tool, l.path, l.err))
		return
	}
	var parts []string
	for _, lo := range l.out.Lists {
		n := 0
		for _, c := range lo.Addresses {
			n += c
		}
		parts = append(parts, fmt.Sprintf("%s as of %s (%s)", lo.List, lo.AsOf, countOf(n, "")))
	}
	logger.InfoContext(ctx, fmt.Sprintf("tool %q: loaded sanctions lists from %q (sha256 %s): %s", tool, l.path, l.out.SHA256, strings.Join(parts, ", ")))
}

// countOf is "1 tron address", "7 tron addresses" or "no tron addresses".
func countOf(n int, chain string) string {
	word, count := "addresses", fmt.Sprint(n)
	switch n {
	case 0:
		count = "no"
	case 1:
		word = "address"
	}
	if chain != "" {
		word = chain + " " + word
	}
	return count + " " + word
}

// describe names the lists in the report's parameters and says what a match
// does.
func (l *sanctionsLists) describe(p *paramsOut, chain string) {
	if l == nil {
		return
	}
	p.SanctionsLists = &l.out
	var parts []string
	for _, lo := range l.out.Lists {
		parts = append(parts, fmt.Sprintf("%s as of %s (%s)", lo.List, lo.AsOf, countOf(lo.Addresses[chain], chain)))
	}
	p.Notes = append(p.Notes, "published sanctions lists matched by address (data sha256 "+l.out.SHA256[:12]+"): "+strings.Join(parts, ", ")+
		"; a listed address counts as one Sanctions label of a sanctions list wherever the report reads labels, so it sets the score and ends a path as such a label does; the reported address itself is matched too: its own listing sets own_listing in the score")
}

// first are the addresses a report on the chain looks up whatever their rank
// among the counterparties, and whether the lists hold more of them than it can
// name. may is whether the reported address can have more counterparties than
// the limit: without it no counterparty is past the limit and nothing is named.
func (l *sanctionsLists) first(chain string, may bool) (addrs []string, tooMany bool) {
	if l == nil || !may {
		return nil, false
	}
	addrs = l.addrs[chain]
	// Bitcoin's counterparties are cut here, not in a statement.
	if chain != "bitcoin" && len(addrs) > listedFirstMax {
		return nil, true
	}
	return addrs, false
}

// cpFirstTerm is the ORDER BY term that puts the named addresses ahead of a
// counterparty statement's LIMIT ("" when there are none); raw writes an address
// as the statement's C column holds it.
func cpFirstTerm(addrs []string, raw func(string) string) string {
	if len(addrs) == 0 {
		return ""
	}
	in := make([]string, len(addrs))
	for i, a := range addrs {
		in[i] = raw(a)
	}
	return "(C IN (" + strings.Join(in, ", ") + ")) DESC, "
}

// byAmount puts the rows of a counterparty statement that named addresses to
// list first in the order of one that named none, so that only which rows were
// read depends on the lists: by amount, a tie by address, as the statement does.
func byAmount(rows []counterparty) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Dir != b.Dir {
			return a.Dir < b.Dir
		}
		if c := a.Raw.Cmp(b.Raw); c != 0 {
			return c > 0
		}
		return a.Address < b.Address
	})
}

// byTransferCount is byAmount for the contacts in other assets, which the
// statement orders by their number of transfers.
func byTransferCount(rows []contact) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Dir != b.Dir {
			return a.Dir < b.Dir
		}
		if a.Transfers != b.Transfers {
			return a.Transfers > b.Transfers
		}
		return a.Address < b.Address
	})
}

// withRow adds to an address's label rows the one a list match stands for: one
// row however many lists name the address, its source their names and its value
// the first name they give the entity.
func (l *sanctionsLists) withRow(chain, addr string, rows []labelRow) []labelRow {
	on := l.match(chain, addr)
	if len(on) == 0 {
		return rows
	}
	row := labelRow{Address: addr, Source: listNames(on), FromList: true}
	for _, lm := range on {
		if row.Value == "" {
			row.Value = lm.Entity
		}
	}
	return append(slices.Clone(rows), row)
}

func listNames(on []listMatch) string {
	names := make([]string, len(on))
	for i, lm := range on {
		names[i] = lm.List
	}
	return strings.Join(names, ", ")
}

// annotate adds the lists to the flags on listed counterparties, with the timing
// of the transfers a flag gives both times of. It makes no flag.
func (l *sanctionsLists) annotate(flags []flagOut, chain string) {
	for _, f := range flags {
		cp, _ := f.Detail["counterparty"].(string)
		on := slices.Clone(l.match(chain, cp))
		if len(on) == 0 {
			continue
		}
		first, _ := f.Detail["first"].(string)
		last, _ := f.Detail["last"].(string)
		for i := range on {
			on[i].Timing = designationTiming(first, last, on[i].DesignatedOn)
		}
		f.Detail["list_source"], f.Detail["sanctions_lists"] = listNames(on), on
	}
}

// listLabel is one label of a published sanctions list.
type listLabel struct {
	Value      string `json:"label_value"`
	Source     string `json:"label_source"`
	RecordedAt string `json:"label_recorded_at"`
}

// listLabels are the labels of sanctions-list sources among rows of the given
// types, each value once (from the source that names an entity first), in the
// order that names an entity. One of them is the label_value of a flag or
// connection; an address can be on several lists. A row of a published list
// (sanctionsLists) is in sanctions_lists.
func (m *method) listLabels(rows []typedLabel, types ...string) []listLabel {
	var ls []typedLabel
	for _, l := range rows {
		if slices.Contains(types, l.Type) && !l.Row.FromList && m.rowClass(l.Row) == sanctionsListClass {
			ls = append(ls, l)
		}
	}
	sort.SliceStable(ls, func(i, j int) bool { return m.rowBefore(ls[i], ls[j]) })
	var out []listLabel
	for _, l := range ls {
		if !slices.ContainsFunc(out, func(o listLabel) bool { return o.Value == l.Row.Value }) {
			out = append(out, listLabel{Value: l.Row.Value, Source: l.Row.Source, RecordedAt: l.Row.RecordedAt})
		}
	}
	return out
}

// selfFlag is the direct_sanctions flag about the reported address itself, when
// a list names it or a label of its own is of a direct sanctions type, and the
// term of the score it sets; nil when there is none. Only a sanctions list sets
// the term, published or as a label of a sanctions-list source: any other label
// is a third party's word about the address. The row that sets it is the one the
// flag names. The flag has no counterparty, no amount and no transfer timing: it
// is about the address, not about a transfer.
func (m *method) selfFlag(chain, addr string, own addressLabels, w weights) (*flagOut, *float64) {
	var term *float64
	var hit typedLabel
	for _, typ := range m.th.DirectSanctionsTypes {
		l, ok := m.firstTypeIn(own, []string{typ})
		// Within a type a row of a sanctions-list source comes first.
		if !ok || m.rowClass(l.Row) != sanctionsListClass {
			continue
		}
		if f := w.ownFactor(typ); term == nil || f > *term {
			term, hit = &f, l
		}
	}
	if term == nil {
		var ok bool
		if hit, ok = m.firstTypeIn(own, m.th.DirectSanctionsTypes); !ok {
			return nil, nil
		}
	}
	on := m.lists.match(chain, addr)
	d := map[string]any{"address": addr, "direction": selfDirection,
		"entity": displayEntity(attribution{Label: hit, Entity: m.rowEntity(hit.Row)}, addr), "entity_type": hit.Type}
	switch {
	case len(on) > 0:
		d["list_source"], d["sanctions_lists"], d["note"] = listNames(on), slices.Clone(on), selfNote
	case term != nil:
		d["note"] = selfLabelNote
	default:
		d["note"] = selfOtherLabelNote
	}
	// The label is named as on a counterparty's flag; beside the lists only when it
	// is what sets the term, which takes weights that rank its type above theirs.
	if len(on) == 0 || hit.Type != sanctionsListType {
		d["label_value"], d["label_source"], d["label_source_class"] = hit.Row.Value, hit.Row.Source, m.rowClass(hit.Row)
		d["label_recorded_at"] = hit.Row.RecordedAt
		if ls := m.listLabels(own.Types, m.th.DirectSanctionsTypes...); len(ls) > 0 {
			d["list_labels"] = ls
		}
	}
	return &flagOut{Type: "direct_sanctions", EvidenceTxs: []string{}, Detail: d}, term
}

// ownSanctionsLabel is the detail of the flag about the reported address itself
// that rests on a label; nil when there is none.
func ownSanctionsLabel(fs []flagOut) map[string]any {
	for _, f := range fs {
		if f.Type == "direct_sanctions" && f.Detail["direction"] == selfDirection && f.Detail["label_value"] != nil {
			return f.Detail
		}
	}
	return nil
}

// selfLists are the lists that name the reported address itself.
func selfLists(rep *reportOut) []listMatch {
	for _, f := range rep.Flags {
		if f.Type == "direct_sanctions" && f.Detail["direction"] == selfDirection {
			on, _ := f.Detail["sanctions_lists"].([]listMatch)
			return on
		}
	}
	return nil
}

// designationTiming places transfers between first and last against the day of
// a designation: before (all on earlier days), on_or_after (none on an earlier
// day) or spans (some of each). It is "" when a date is not known. It says when
// the transfers were made, not what they were: the list gives a day, not an
// hour, and a transfer on that day counts as on_or_after.
func designationTiming(first, last, designated string) string {
	if designated == "" || len(first) < len(time.DateOnly) || len(last) < len(time.DateOnly) {
		return ""
	}
	switch {
	case last[:len(time.DateOnly)] < designated:
		return "before"
	case first[:len(time.DateOnly)] >= designated:
		return "on_or_after"
	}
	return "spans"
}

// timingText is a timing in words, for the human report.
var timingText = map[string]string{
	"before":      " (before the designation date)",
	"on_or_after": " (on or after the designation date)",
	"spans":       " (some before the designation date, some on or after it)",
}

// listEntry is a list's entry for an address in words: the entity and the
// designation date, as far as the list gives them.
func listEntry(lm listMatch) string {
	var parts []string
	if lm.Entity != "" {
		parts = append(parts, short(lm.Entity))
	}
	if lm.DesignatedOn != "" {
		parts = append(parts, "designated "+lm.DesignatedOn)
	}
	return strings.Join(parts, ", ")
}

// ownListLine says that a sanctions list names the reported address itself; ""
// when none does. It is printed beside the score, after the own-label line, with
// what it puts under it.
func ownListLine(rep *reportOut) string {
	var parts []string
	for _, lm := range selfLists(rep) {
		part := fmt.Sprintf("%s as of %s", lm.List, lm.AsOf)
		if e := listEntry(lm); e != "" {
			part += " (" + e + ")"
		}
		parts = append(parts, part)
	}
	d := ownSanctionsLabel(rep.Flags)
	if len(parts) > 0 {
		if d != nil {
			parts = append(parts, "the "+ownLabelText(d, ""))
		}
		return fmt.Sprintf("The address itself is on a sanctions list (own_listing %.2f in the score): %s.", *rep.Score.OwnListing, strings.Join(parts, "; "))
	}
	if d != nil && rep.Score.OwnListing != nil {
		what, labels := "a label of a sanctions list", strings.TrimPrefix(ownLabelText(d, ""), "label ")
		if l, ok := strings.CutPrefix(labels, "labels "); ok {
			what, labels = "labels of sanctions lists", l
		}
		return fmt.Sprintf("The address itself carries %s (own_listing %.2f in the score): %s.", what, *rep.Score.OwnListing, labels)
	}
	return ""
}

// ownLabelText is the label of ownSanctionsLabel in words: its value, what is
// said after it, and when it was recorded, if it says; of several labels of
// published lists, each.
func ownLabelText(d map[string]any, after string) string {
	one := func(value, at string) string {
		s := short(value) + after
		if at != "" {
			s += ", recorded " + at
		}
		return s
	}
	ls, _ := d["list_labels"].([]listLabel)
	if len(ls) < 2 {
		at, _ := d["label_recorded_at"].(string)
		return "label " + one(fmt.Sprint(d["label_value"]), at)
	}
	var parts []string
	for _, l := range ls {
		parts = append(parts, one(l.Value, l.RecordedAt))
	}
	return "labels " + strings.Join(parts, "; ")
}

// writeListMatches lists under a flag's headline the list matches its rows rest
// on, the designation date beside the transfer times where a row has them, and
// the reported address's own label when its flag rests on one.
func writeListMatches(b *strings.Builder, fs []flagOut) {
	var lines []string
	if d := ownSanctionsLabel(fs); d != nil {
		scored := "not part of the score"
		if d["label_source_class"] == sanctionsListClass {
			scored = "own_listing in the score"
		}
		lines = append(lines, fmt.Sprintf("  - the address itself: the %s (%s)", ownLabelText(d, fmt.Sprintf(" (%v)", d["label_source_class"])), scored))
	}
	for _, f := range fs {
		on, _ := f.Detail["sanctions_lists"].([]listMatch)
		for _, lm := range on {
			line := fmt.Sprintf("  - on the %s list as of %s: ", lm.List, lm.AsOf)
			self := f.Detail["direction"] == selfDirection
			if self {
				line += "the address itself"
			} else {
				line += fmt.Sprintf("`%v`", f.Detail["counterparty"])
			}
			if e := listEntry(lm); e != "" {
				line += ", " + e
			}
			if self {
				line += " (own_listing in the score)"
			} else {
				line += "; " + transfersText(f.Detail) + timingText[lm.Timing]
			}
			lines = append(lines, line)
		}
	}
	for i, line := range lines {
		if i >= markdownListCap {
			fmt.Fprintf(b, "  - … and %d more\n", len(lines)-markdownListCap)
			break
		}
		fmt.Fprintf(b, "%s\n", line)
	}
}

// transfersText is a flag's transfers in words: the direction, the amount, how
// many and when, as far as the flag gives them.
func transfersText(d map[string]any) string {
	s := fmt.Sprint(d["direction"])
	if amt, _ := d["amount"].(string); amt != "" {
		s += " " + amt
	}
	s += fmt.Sprintf(", %v transfer", d["transfers"])
	if n, _ := d["transfers"].(int64); n != 1 {
		s += "s"
	}
	first, _ := d["first"].(string)
	last, _ := d["last"].(string)
	switch {
	case first == "" || last == "":
	case first == last:
		s += " at " + first
	default:
		s += " from " + first + " to " + last
	}
	return s
}
