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
	"bytes"
	"context"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// cutSource is a chain source whose counterparty statement answers as the
// server does: ordered as the statement asks and cut at its limit.
type cutSource struct {
	httpSource
	set func(stmt string)
}

func (f *cutSource) RunRequest(ctx context.Context, req *http.Request) (any, error) {
	body, _ := io.ReadAll(req.Body)
	req.Body = io.NopCloser(bytes.NewReader(body))
	if s := string(body); strings.Contains(s, "AS Dir_Counterparties") {
		f.set(s)
	}
	return f.httpSource.RunRequest(ctx, req)
}

const listedEth = "0x7f367cc41522ce07553e823bf3be79a889debe1b"

var (
	cpFirstRe   = regexp.MustCompile(`ORDER BY Dir, R DESC, (.*)if\(R = 1, raw, toUInt256\(n\)\) DESC, C\nLIMIT ([0-9]+) BY Dir, R\n`)
	firstRowsRe = regexp.MustCompile(`^\(C IN \((.*)\)\) DESC, $`)
	listedRe    = regexp.MustCompile(`unhex\('([0-9a-f]{40})'\)|base58Decode\('(T[1-9A-HJ-NP-Za-km-z]{33})'\)`)
)

// firstIn are the addresses a counterparty statement puts ahead of its limit.
func firstIn(t *testing.T, stmt string) []string {
	t.Helper()
	m := cpFirstRe.FindStringSubmatch(stmt)
	if m == nil {
		t.Fatalf("no ORDER BY in:\n%s", stmt)
	}
	if m[1] == "" {
		return nil
	}
	in := firstRowsRe.FindStringSubmatch(m[1])
	if in == nil {
		t.Fatalf("the ORDER BY term %q", m[1])
	}
	var out []string
	for _, a := range listedRe.FindAllStringSubmatch(in[1], -1) {
		if a[1] != "" {
			out = append(out, "0x"+a[1])
		} else {
			out = append(out, a[2])
		}
	}
	return out
}

// serve is what the server answers of one R group.
func serve(t *testing.T, stmt string, all []map[string]any, by string) []map[string]any {
	first := firstIn(t, stmt)
	limit := int(asInt(cpFirstRe.FindStringSubmatch(stmt)[2]))
	rows := slices.Clone(all)
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a["Dir"] != b["Dir"] {
			return asStr(a["Dir"]) < asStr(b["Dir"])
		}
		if fa, fb := slices.Contains(first, asStr(a["Counterparty"])), slices.Contains(first, asStr(b["Counterparty"])); fa != fb {
			return fa
		}
		if c := asBig(a[by]).Cmp(asBig(b[by])); c != 0 {
			return c > 0
		}
		return asStr(a["Counterparty"]) < asStr(b["Counterparty"])
	})
	var out []map[string]any
	n := map[any]int{}
	for _, r := range rows {
		if n[r["Dir"]]++; n[r["Dir"]] <= limit {
			out = append(out, r)
		}
	}
	return out
}

// received4 is a wallet with four receipts, the smallest from small.
func received4(small string) (*fakeChain, []map[string]any) {
	totals := [4]string{"4", "4", "2900000000", "2900000000"}
	row := func(cp, raw string) map[string]any { return edgeRow("in", cp, raw, raw, raw, 1, totals, "aa") }
	return &fakeChain{assets: []map[string]any{usdtAssetRow("2900000000", "0", 4, 0)}},
		[]map[string]any{row(plainSender, "900000000"), row(ofacSeven[1], "800000000"), row(ofacSeven[2], "700000000"), row(small, "500000000")}
}

func tronLimited(t *testing.T, chain *fakeChain, edges, other []map[string]any, limit int, labels *fakeLabels, change func(*MethodConfig)) Tool {
	t.Helper()
	tool := newTestToolWith(t, chain, labels, change)
	tool.m.th.CounterpartyLimit = limit
	tool.chains = map[string]httpSource{"tron": &cutSource{httpSource: chain, set: func(s string) {
		chain.edges, chain.other = serve(t, s, edges, "Raw"), serve(t, s, other, "n")
	}}}
	return tool
}

// TestListedCounterpartyPastTheLimit: a listed counterparty is looked up and
// matched whatever its rank by amount, in both views, and the amounts of the
// report still add up.
func TestListedCounterpartyPastTheLimit(t *testing.T) {
	path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", ofacSeven[0], "EXAMPLE PARTY", ""), rowJSON("tron", ofacSeven[6], "", ""))))
	const note = "those on a published sanctions list were looked up whatever their amount"
	for _, view := range []string{"direct", "all"} {
		run := func(change func(*MethodConfig)) (map[string]any, []string) {
			chain, edges := received4(ofacSeven[0])
			tool := tronLimited(t, chain, edges, nil, 2, &fakeLabels{}, change)
			out := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target, "view": view}))
			return out, chain.statements
		}
		// Without the lists it is past the limit, the defect.
		out, _ := run(func(*MethodConfig) {})
		if fs := flagsOf(out, "direct_sanctions"); len(fs) != 0 || out["score"].(map[string]any)["value"] != float64(45) {
			t.Fatalf("%s: the fixture has nothing past the limit: %v", view, fs)
		}
		out, stmts := run(withLists(path))
		fs := flagsOf(out, "direct_sanctions")
		if len(fs) != 1 || fs[0]["detail"].(map[string]any)["counterparty"] != ofacSeven[0] {
			t.Errorf("%s: flags %v", view, fs)
		}
		if sc := out["score"].(map[string]any); sc["value"] != float64(100) || sc["direct_floor"] != float64(100) {
			t.Errorf("%s: score %v", view, sc)
		}
		p := out["params"].(map[string]any)
		if p["complete"] != false || !hasCut(out) || !strings.Contains(fmt.Sprint(p["notes"]), note) {
			t.Errorf("%s: complete %v, cut %v, notes %v", view, p["complete"], hasCut(out), p["notes"])
		}
		checkNotesUserSafe(t, map[string]any{"params": p, "unnamed_connections": []any{}})
		for _, c := range p["cuts"].([]any) {
			if c := c.(map[string]any); c["reason"] == "counterparty_limit" && c["direction"] == "received" && c["counterparties"] != float64(2) {
				t.Errorf("%s: cut %v", view, c)
			}
		}
		if un := out["unattributed"].(map[string]any)["received"]; un != "2400.000000" {
			t.Errorf("%s: unattributed %v, want the total less the listed counterparty's", view, un)
		}
		if view == "all" {
			// The fixture has no second hop for the other two to hold on.
			for _, k := range []string{"conservation", "no_over_attribution", "summary_reconciles"} {
				if v := p["invariants"].(map[string]any)[k]; v != "ok" {
					t.Errorf("invariant %s: %v", k, v)
				}
			}
			if by := out["unattributed_by_cut"].(map[string]any)["received"].(map[string]any)["counterparty_limit"]; by != "1500.000000" {
				t.Errorf("counterparty_limit amount %v", by)
			}
		}
		n := 0
		for _, s := range stmts {
			if strings.Contains(s, "AS Dir_Counterparties") {
				n++
				if got := firstIn(t, s); !slices.Equal(got, []string{ofacSeven[0], ofacSeven[6]}) {
					t.Errorf("%s: the statement names %v", view, got)
				}
			}
		}
		if n != 1 {
			t.Errorf("%s: %d counterparty statements, want 1", view, n)
		}
	}

	// A contact in another asset, the one with the fewest transfers.
	chain, edges := received4(ofacSeven[3])
	contact := func(cp string, n int) map[string]any {
		return edgeRow("out", cp, "500", "500", "500", n, [4]string{"3", "60", "500", "500"}, "ff")
	}
	tool := tronLimited(t, chain, edges, []map[string]any{contact(ofacSeven[4], 40), contact(ofacSeven[5], 19), contact(ofacSeven[0], 1)}, 1, &fakeLabels{}, withLists(path))
	out := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))
	if fs := flagsOf(out, "other_asset_direct_risk"); len(fs) != 1 || fs[0]["detail"].(map[string]any)["counterparty"] != ofacSeven[0] {
		t.Errorf("flags %v", out["flags"])
	}
	if !strings.Contains(fmt.Sprint(out["params"].(map[string]any)["notes"]), note) {
		t.Errorf("notes: %v", out["params"].(map[string]any)["notes"])
	}
}

// TestListedFirstKeepsTheOrder: the report reads the rows by amount, so a listed
// counterparty that was read first is not reported ahead of a larger one.
func TestListedFirstKeepsTheOrder(t *testing.T) {
	path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", ofacSeven[0], "EXAMPLE PARTY", ""))))
	labels := &fakeLabels{rows: map[string][]map[string]any{}}
	for _, a := range []string{plainSender, ofacSeven[4], ethPlain, "0x00000000000000000000000000000000000000ee"} {
		labels.rows[a] = []map[string]any{labelOf("sanctioned-entity", "sanctioned-xinbi-guarantee", "ofac")}
	}
	chain, edges := received4(ofacSeven[0])
	others := []map[string]any{}
	for i, a := range []string{ofacSeven[4], ofacSeven[0]} {
		others = append(others, edgeRow("out", a, "500", "500", "500", 9-i, [4]string{"2", "17", "500", "500"}, "ff"))
	}
	tool := tronLimited(t, chain, edges, others, 3, labels, withLists(path))
	out := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))
	if got := firstIn(t, chain.statements[len(chain.statements)-1]); !slices.Equal(got, []string{ofacSeven[0]}) {
		t.Fatalf("the statement names %v", got)
	}
	if f := out["score"].(map[string]any)["direct_floor_from"].(map[string]any)["counterparty"]; f != plainSender {
		t.Errorf("the floor is set by %v, not by the larger counterparty", f)
	}
	fs := flagsOf(out, "direct_sanctions")
	if len(fs) != 2 || fs[0]["detail"].(map[string]any)["counterparty"] != plainSender {
		t.Errorf("flags %v", fs)
	}
	fs = flagsOf(out, "other_asset_direct_risk")
	if len(fs) != 2 || fs[0]["detail"].(map[string]any)["counterparty"] != ofacSeven[4] {
		t.Errorf("flags %v", fs)
	}

	// The same on Ethereum.
	ethPath := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("ethereum", listedEth, "EXAMPLE PARTY", ""))))
	eth := &fakeEthChain{price: "2500", assets: []map[string]any{ethNativeAssetRow("6000000000000000000", "0", 3, 0)}}
	totals := [4]string{"2", "2", "6000000000000000000", "6000000000000000000"}
	ethRows := []map[string]any{
		edgeRow("in", ethPlain, "4000000000000000000", "4000000000000000000", "4000000000000000000", 1, totals, "aa"),
		edgeRow("in", listedEth, "2000000000000000000", "2000000000000000000", "2000000000000000000", 1, totals, "bb")}
	ethOther := []map[string]any{
		edgeRow("out", "0x00000000000000000000000000000000000000ee", "500", "500", "500", 9, totals, "ff"),
		edgeRow("out", listedEth, "500", "500", "500", 8, totals, "ff")}
	et := newEthTestToolWith(t, eth, labels, withLists(ethPath))
	et.m.th.CounterpartyLimit = 2
	et.chains = map[string]httpSource{"ethereum": &cutSource{httpSource: eth, set: func(s string) {
		if got := firstIn(t, s); !slices.Equal(got, []string{listedEth}) {
			t.Errorf("the statement names %v", got)
		}
		eth.edges, eth.other = serve(t, s, ethRows, "Raw"), serve(t, s, ethOther, "n")
		if eth.edges[0]["Counterparty"] != listedEth || eth.other[0]["Counterparty"] != listedEth {
			t.Errorf("the server's rows do not begin with the listed address")
		}
	}}}
	out = decode(t, invokeReport(t, et, eth, map[string]any{"chain": "ethereum", "address": ethTarget, "asset": "ETH"}))
	for _, c := range []struct{ typ, want string }{{"direct_sanctions", ethPlain}, {"other_asset_direct_risk", "0x00000000000000000000000000000000000000ee"}} {
		if fs := flagsOf(out, c.typ); len(fs) != 2 || fs[0]["detail"].(map[string]any)["counterparty"] != c.want {
			t.Errorf("%s: %v", c.typ, fs)
		}
	}
	if f := out["score"].(map[string]any)["direct_floor_from"].(map[string]any)["counterparty"]; f != ethPlain {
		t.Errorf("the floor is set by %v, not by the larger counterparty", f)
	}

	// The order of a statement that names nobody, ties included.
	var rows []counterparty
	var cons []contact
	for _, r := range []struct {
		d direction
		a string
		n int64
	}{{received, "b", 5}, {sent, "z", 9}, {received, "a", 5}, {received, "c", 7}, {sent, "y", 10}} {
		rows = append(rows, counterparty{Dir: r.d, Address: r.a, Raw: big.NewInt(r.n)})
		cons = append(cons, contact{Dir: r.d, Address: r.a, Transfers: r.n})
	}
	byAmount(rows)
	byTransferCount(cons)
	var got, gotCons []string
	for i := range rows {
		got, gotCons = append(got, rows[i].Address), append(gotCons, cons[i].Address)
	}
	if want := []string{"c", "a", "b", "y", "z"}; !slices.Equal(got, want) || !slices.Equal(gotCons, want) {
		t.Errorf("order %v, %v, want %v", got, gotCons, want)
	}
}

// TestListedFirstOnlyWhenNeeded: a statement names the listed addresses of its
// chain only for an address that can have more counterparties than the limit;
// every other one is, to the byte, what it is without the lists.
func TestListedFirstOnlyWhenNeeded(t *testing.T) {
	path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", ofacSeven[0], "", ""), rowJSON("bitcoin", btcPlain, "", ""))))
	stmt := func(nIn, nOut, limit int, truncated bool, change func(*MethodConfig)) string {
		chain, edges := received4(ofacSeven[0])
		chain.assets = []map[string]any{usdtAssetRow("2900000000", "0", nIn, nOut)}
		if truncated {
			for len(chain.assets) < 200 {
				r := usdtAssetRow("0", "0", 0, 0)
				r["Contract"] = ofacSeven[0]
				chain.assets = append(chain.assets, r)
			}
		}
		tool := tronLimited(t, chain, edges, nil, limit, &fakeLabels{}, change)
		// The limit cuts the fixture's rows; the report is not looked at. Its pin
		// and the time it has left are not compared.
		invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target})
		for _, s := range chain.statements {
			if strings.Contains(s, "AS Dir_Counterparties") {
				return regexp.MustCompile(`max_execution_time = [0-9]+`).ReplaceAllString(pinRe.ReplaceAllString(s, "PIN"), "TIME")
			}
		}
		t.Fatal("no counterparty statement")
		return ""
	}
	none := func(*MethodConfig) {}
	for _, c := range []struct {
		name             string
		nIn, nOut, limit int
		truncated        bool
		named            bool
	}{
		{"fewer transfers than the limit", 4, 0, 5, false, false},
		{"as many", 4, 0, 4, false, false},
		{"more", 4, 0, 3, false, true},
		{"more sends", 0, 4, 3, false, true},
		{"not every asset was read", 4, 0, 5, true, true},
	} {
		with, without := stmt(c.nIn, c.nOut, c.limit, c.truncated, withLists(path)), stmt(c.nIn, c.nOut, c.limit, c.truncated, none)
		if (with != without) != c.named || (len(firstIn(t, with)) > 0) != c.named || len(firstIn(t, without)) != 0 {
			t.Errorf("%s: named %v, the statement without the lists names %v", c.name, firstIn(t, with), firstIn(t, without))
		}
		term := cpFirstRe.FindStringSubmatch(with)[1]
		if strings.Replace(with, term, "", 1) != without {
			t.Errorf("%s: the statement differs in more than the term:\n%s\n%s", c.name, with, without)
		}
		// The addresses of this chain only.
		if want := "(C IN (" + tronRaw(ofacSeven[0]) + ")) DESC, "; c.named && term != want {
			t.Errorf("%s: term %q, want %q", c.name, term, want)
		}
	}
	// The longest text a statement can have, with the settings it carries.
	in := cpInput{Addr: at5Target, Asset: tronAsset{Contract: usdtContract, Symbol: "USDT"}, MinRaw: big.NewInt(1), DustRaw: big.NewInt(1), Limit: 5000, MaxRows: 200000000, MaxSecs: 49}
	for range listedFirstMax {
		in.First = append(in.First, ofacSeven[0])
	}
	if n := len(counterpartiesStatement(in)); n > 200000 {
		t.Errorf("a statement of %d bytes", n)
	}
	// No listed address on the chain.
	btcOnly := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("bitcoin", btcPlain, "", ""))))
	if got := firstIn(t, stmt(4, 0, 3, false, withLists(btcOnly))); got != nil {
		t.Errorf("no listed Tron address, and the statement names %v", got)
	}
}

// TestListedFirstEthereum: the same on Ethereum, and the bound on how many
// addresses one statement names.
func TestListedFirstEthereum(t *testing.T) {
	run := func(n int) (map[string]any, string) {
		var rows []string
		for i := range n - 1 {
			rows = append(rows, rowJSON("ethereum", fmt.Sprintf("0x%040x", i+1), "", ""))
		}
		rows = append(rows, rowJSON("ethereum", "0x"+strings.ToUpper(listedEth[2:]), "EXAMPLE PARTY", ""))
		path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rows...)))
		eth := &fakeEthChain{price: "2500", assets: []map[string]any{ethNativeAssetRow("9000000000000000000", "0", 3, 0)}}
		totals := [4]string{"3", "3", "9000000000000000000", "9000000000000000000"}
		var edges []map[string]any
		for a, raw := range map[string]string{ethPlain: "4000000000000000000", "0x00000000000000000000000000000000000000ff": "3000000000000000000", listedEth: "2000000000000000000"} {
			edges = append(edges, edgeRow("in", a, raw, raw, raw, 1, totals, "aa"))
		}
		tool := newEthTestToolWith(t, eth, &fakeLabels{}, withLists(path))
		tool.m.th.CounterpartyLimit = 1
		tool.chains = map[string]httpSource{"ethereum": &cutSource{httpSource: eth, set: func(s string) { eth.edges = serve(t, s, edges, "Raw") }}}
		out := decode(t, invokeReport(t, tool, eth, map[string]any{"chain": "ethereum", "address": ethTarget, "asset": "ETH"}))
		for _, s := range eth.statements {
			if strings.Contains(s, "AS Dir_Counterparties") {
				return out, s
			}
		}
		t.Fatal("no counterparty statement")
		return nil, ""
	}
	out, s := run(1)
	if got := firstIn(t, s); !slices.Equal(got, []string{listedEth}) {
		t.Errorf("the statement names %v", got)
	}
	if fs := flagsOf(out, "direct_sanctions"); len(fs) != 1 || fs[0]["detail"].(map[string]any)["counterparty"] != listedEth {
		t.Errorf("flags %v", out["flags"])
	}
	if _, s := run(listedFirstMax); len(firstIn(t, s)) != listedFirstMax || !slices.IsSorted(firstIn(t, s)) {
		t.Errorf("%d addresses named, sorted %v", len(firstIn(t, s)), slices.IsSorted(firstIn(t, s)))
	}
	// More than a statement names: none of them, and the report says so.
	out, s = run(listedFirstMax + 1)
	notes := fmt.Sprint(out["params"].(map[string]any)["notes"])
	if firstIn(t, s) != nil || len(flagsOf(out, "direct_sanctions")) != 0 || !strings.Contains(notes, "a listed counterparty past the counterparty limit is not matched") || strings.Contains(notes, "whatever their amount") {
		t.Errorf("named %d, notes %s", len(firstIn(t, s)), notes)
	}
}

// TestListedFirstBitcoin: the limit keeps a listed counterparty; the totals are
// those of every counterparty.
func TestListedFirstBitcoin(t *testing.T) {
	var cps []counterparty
	for i, a := range []string{"e", "d", "c", "b", "a"} {
		n := big.NewInt(int64(i + 1))
		cps = append(cps, counterparty{Address: a, Transfers: 1, Raw: n, RawAboveMin: n})
	}
	for _, c := range []struct {
		limit int
		first []string
		want  string
	}{
		{2, nil, "a b"}, {2, []string{"e"}, "a e"}, {2, []string{"a"}, "a b"}, {2, []string{"d", "e"}, "d e"},
		{2, []string{"c", "d", "e"}, "c d"}, {9, []string{"e"}, "a b c d e"}, {2, []string{"x"}, "a b"},
	} {
		rows, tot := btcDirTotals(slices.Clone(cps), c.limit, c.first, false)
		var got []string
		for _, r := range rows {
			got = append(got, r.Address)
		}
		if strings.Join(got, " ") != c.want || tot.counterparties != 5 || tot.raw.Int64() != 15 || tot.rawAboveMin.Int64() != 15 || tot.transfers != 5 {
			t.Errorf("limit %d, first %v: %v, totals %+v", c.limit, c.first, got, tot)
		}
	}

	// In a report: the smallest counterparty of each direction, listed.
	run := func(limit int, listed ...string) map[string]any {
		row := []string{rowJSON("bitcoin", decoys["bitcoin"], "", "")}
		for _, a := range listed {
			row = append(row, rowJSON("bitcoin", a, "EXAMPLE PARTY", ""))
		}
		path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", row...)))
		btc := btcSampleChain()
		tool := eqTool(t, eqFixture{chain: "bitcoin", target: btcTarget}, btc, &fakeLabels{}, withLists(path))
		if limit > 0 {
			tool.m.th.CounterpartyLimit = limit
		}
		return decode(t, invokeReport(t, tool, btc, map[string]any{"chain": "bitcoin", "address": btcTarget}))
	}
	whole := run(0)
	matched := 0
	for _, dir := range []string{"received", "sent"} {
		var rows []map[string]any
		for _, u := range whole["unnamed_connections"].([]any) {
			if u := u.(map[string]any); nonZeroAmount(u[dir].(string)) {
				rows = append(rows, u)
			}
		}
		if len(rows) < 2 {
			continue
		}
		sort.Slice(rows, func(i, j int) bool { return rawUnits(rows[i][dir].(string)).Cmp(rawUnits(rows[j][dir].(string))) < 0 })
		small := rows[0]["address"].(string)
		if fs := flagsOf(run(1), "direct_sanctions"); len(fs) != 0 {
			t.Fatalf("flags without a match: %v", fs)
		}
		out := run(1, small)
		fs := flagsOf(out, "direct_sanctions")
		if len(fs) == 0 || fs[0]["detail"].(map[string]any)["counterparty"] != small {
			t.Errorf("%s: %s is not matched past the limit: %v", dir, small, out["flags"])
			continue
		}
		matched++
		if out["summary"].(map[string]any)[dir] != whole["summary"].(map[string]any)[dir] {
			t.Errorf("%s: the total moved", dir)
		}
		if notes := fmt.Sprint(out["params"].(map[string]any)["notes"]); !strings.Contains(notes, "whatever their amount") {
			t.Errorf("notes: %s", notes)
		}
	}
	if matched == 0 {
		t.Error("no direction of the fixture has two counterparties, so the report proves nothing")
	}

	// A Bitcoin transaction has many counterparties: the number of transfers says
	// nothing of theirs. Two transfers, three senders, a limit of two.
	btc := btcSampleChain()
	btc.inputs = map[btcTxKey][]map[string]any{{Block: 100, TxIndex: 5}: {
		btcPartRowM(100, 5, btcExch, "0.50000000", "1.00000000", ""),
		btcPartRowM(100, 5, btcSanc, "0.30000000", "1.00000000", ""),
		btcPartRowM(100, 5, btcPlain, "0.20000000", "1.00000000", "")}}
	btc.outputs = map[btcTxKey][]map[string]any{}
	path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("bitcoin", btcPlain, "EXAMPLE PARTY", ""))))
	tool := eqTool(t, eqFixture{chain: "bitcoin", target: btcTarget}, btc, &fakeLabels{}, withLists(path))
	tool.m.th.CounterpartyLimit = 2
	out := decode(t, invokeReport(t, tool, btc, map[string]any{"chain": "bitcoin", "address": btcTarget}))
	if fs := flagsOf(out, "direct_sanctions"); !hasCut(out) || len(fs) != 1 || fs[0]["detail"].(map[string]any)["counterparty"] != btcPlain {
		t.Errorf("cut %v, flags %v", hasCut(out), out["flags"])
	}

	// It is not bounded by what one statement can name.
	l := &sanctionsLists{addrs: map[string][]string{"bitcoin": make([]string, listedFirstMax+1), "tron": make([]string, listedFirstMax+1)}}
	for chain, want := range map[string]int{"bitcoin": listedFirstMax + 1, "tron": 0, "ethereum": 0} {
		if as, tooMany := l.first(chain, true); len(as) != want || tooMany != (chain == "tron") {
			t.Errorf("%s: %d addresses, too many %v", chain, len(as), tooMany)
		}
	}
}

// TestListedFirstNoteOnlyOnACut: a report that cut nothing says nothing of it,
// also when its statement named the listed addresses.
func TestListedFirstNoteOnlyOnACut(t *testing.T) {
	path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", ofacSeven[0], "", ""))))
	for _, limit := range []int{4, 3} {
		chain, edges := received4(ofacSeven[0])
		chain.assets = []map[string]any{usdtAssetRow("2900000000", "0", 40, 0)}
		tool := tronLimited(t, chain, edges, nil, limit, &fakeLabels{}, withLists(path))
		out := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))
		if got := strings.Contains(fmt.Sprint(out["params"].(map[string]any)["notes"]), "whatever their amount"); got != (limit == 3) {
			t.Errorf("limit %d: note %v", limit, got)
		}
	}
	// A cut among the contacts in other assets alone.
	cc, cedges := received4(ofacSeven[0])
	other := []map[string]any{}
	for i, a := range []string{ofacSeven[1], ofacSeven[2], ofacSeven[3], ofacSeven[4], ofacSeven[5]} {
		other = append(other, edgeRow("out", a, "500", "500", "500", 9-i, [4]string{"5", "35", "500", "500"}, "ff"))
	}
	token := usdtAssetRow("0", "500", 0, 35)
	token["Contract"] = ofacSeven[6]
	cc.assets = append(cc.assets, token)
	ct := tronLimited(t, cc, cedges, other, 4, &fakeLabels{}, withLists(path))
	co := decode(t, invokeReport(t, ct, cc, map[string]any{"chain": "tron", "address": at5Target, "asset": usdtContract}))
	if notes := fmt.Sprint(co["params"].(map[string]any)["notes"]); hasCut(co) || !strings.Contains(notes, "whatever their amount") {
		t.Errorf("counterparties cut %v, notes %s", hasCut(co), notes)
	}
	// Without the lists, on a cut.
	chain, edges := received4(ofacSeven[0])
	tool := tronLimited(t, chain, edges, nil, 3, &fakeLabels{}, func(*MethodConfig) {})
	out := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))
	if notes := fmt.Sprint(out["params"].(map[string]any)["notes"]); strings.Contains(notes, "sanctions list") {
		t.Errorf("notes: %s", notes)
	}
}
