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
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/googleapis/mcp-toolbox/internal/sources"
)

// A listed address behaves as if it carried one label row of a sanctions-list
// source typed Sanctions. The tests here hold a report in which a list names an
// address to the report of the same fixture in which the labels source gives it
// an `ofac` row instead.

// ofacRow is the label row a list match stands for.
func ofacRow() map[string]any {
	return map[string]any{"label_type": "sanctioned-entity", "label_value": "sanctioned-by-ofac-example-party", "source": "ofac", "recorded_at": "2026-09-16 00:00:00"}
}

// decoys are valid addresses no fixture meets: both reports have a list loaded.
var decoys = map[string]string{
	"tron":     ofacSeven[6],
	"ethereum": "0x00000000000000000000000000000000deadbeef",
	"bitcoin":  "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3",
}

type eqFixture struct {
	name          string
	chain, target string
	listed        string
	src           func() sources.Source
	p             map[string]any
	// rows are the other label rows of the listed address, others those of
	// other addresses.
	rows   []map[string]any
	others map[string][]map[string]any
	change func(*MethodConfig)
	// want are what the list-only report must show, so that an equality is not
	// one of two reports that both show nothing: flag types, or "connection"
	// (a Sanctions one), "no connection", "floor", "no floor", "same entity".
	want []string
	// otherSources leaves other_sources out: the label report has two rows of
	// one source where the list report has two sources, and that is what the
	// field lists (TestSanctionsListAndLabelOneFlag pins it).
	otherSources bool
}

// eqTool builds the fixture's tool for its chain.
func eqTool(t *testing.T, f eqFixture, src sources.Source, labels *fakeLabels, change func(*MethodConfig)) Tool {
	t.Helper()
	switch f.chain {
	case "ethereum":
		return newEthTestToolWith(t, src.(*fakeEthChain), labels, change)
	case "bitcoin":
		tool := newBtcTestTool(t, src.(*fakeBtcChain), labels)
		mc := loadMethodConfig(t)
		change(&mc)
		m, err := compileMethod(mc)
		if err != nil {
			t.Fatalf("compileMethod: %v", err)
		}
		tool.m = m
		return tool
	}
	return newTestToolWith(t, src.(*fakeChain), labels, change)
}

// eqRun is one report of a fixture: the list names the address or not, the
// labels source has the ofac row or not.
func eqRun(t *testing.T, f eqFixture, onList, ofac bool) map[string]any {
	t.Helper()
	row := rowJSON(f.chain, decoys[f.chain], "", "")
	if onList {
		row = rowJSON(f.chain, f.listed, "example-party", "2026-09-01")
	}
	path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", row)))
	labels := &fakeLabels{rows: map[string][]map[string]any{}}
	for a, rows := range f.others {
		labels.rows[a] = cloneRows(rows)
	}
	labels.rows[f.listed] = append(labels.rows[f.listed], cloneRows(f.rows)...)
	if ofac {
		labels.rows[f.listed] = append(labels.rows[f.listed], ofacRow())
	}
	src := f.src()
	tool := eqTool(t, f, src, labels, func(mc *MethodConfig) {
		if f.change != nil {
			f.change(mc)
		}
		withLists(path)(mc)
	})
	p := map[string]any{"chain": f.chain, "address": f.target}
	maps.Copy(p, f.p)
	raw, err := json.Marshal(invokeReport(t, tool, src, p))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(eqStamp(string(raw))), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func cloneRows(rows []map[string]any) []map[string]any {
	out := make([]map[string]any, len(rows))
	for i, r := range rows {
		out[i] = maps.Clone(r)
	}
	return out
}

// eqStamp blanks what differs between any two runs, and the identity of the
// data file (the two reports have different ones).
func eqStamp(s string) string {
	s = regexp.MustCompile(`20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z`).ReplaceAllString(s, "T")
	s = regexp.MustCompile(`"(timing_ms|elapsed_ms)":[0-9]+`).ReplaceAllString(s, `"$1":0`)
	s = regexp.MustCompile(`"sha256":"[0-9a-f]{64}"`).ReplaceAllString(s, `"sha256":"S"`)
	return regexp.MustCompile(`data sha256 [0-9a-f]{12}`).ReplaceAllString(s, "data sha256 S")
}

// eqExcluded are the only fields that may differ: where the row came from, and
// what the list adds to a flag. label_source_class, the entity, the amounts, the
// score, the cuts and every other field are compared.
var (
	eqConnExcluded = []string{"label_value", "label_source", "label_recorded_at"}
	eqFlagExcluded = []string{"label_value", "label_source", "label_recorded_at", "list_source", "sanctions_lists"}
)

func eqNormal(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	for _, x := range c["connections"].([]any) {
		for _, k := range eqConnExcluded {
			delete(x.(map[string]any), k)
		}
	}
	for _, x := range c["flags"].([]any) {
		d := x.(map[string]any)["detail"].(map[string]any)
		for _, k := range eqFlagExcluded {
			delete(d, k)
		}
	}
	return c
}

// eqDiff lists the top-level fields in which two reports differ.
func eqDiff(a, b map[string]any) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(a)) {
		x, _ := json.Marshal(a[k])
		y, _ := json.Marshal(b[k])
		if string(x) != string(y) {
			out = append(out, fmt.Sprintf("%s:\n   list  %s\n   label %s", k, x, y))
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k+": only in the label report")
		}
	}
	return out
}

func eqHas(out map[string]any, want string) bool {
	score := out["score"].(map[string]any)
	var conn map[string]any
	for _, c := range out["connections"].([]any) {
		if cm := c.(map[string]any); cm["entity_type"] == "Sanctions" && cm["entity"] == "example-party" {
			conn = cm
		}
	}
	switch want {
	case "connection":
		return conn != nil && conn["label_source"] == "OFAC SDN" && conn["label_source_class"] == "sanctions-list"
	case "no connection":
		return conn == nil
	case "same entity":
		return conn != nil && conn["same_entity"] == true
	case "floor":
		return score["direct_floor"] == float64(100) && score["value"] == float64(100)
	case "no floor":
		return score["direct_floor"] == float64(0)
	}
	if no, ok := strings.CutPrefix(want, "no "); ok {
		return len(flagsOf(out, no)) == 0
	}
	for _, f := range flagsOf(out, want) {
		if f["detail"].(map[string]any)["list_source"] == "OFAC SDN" {
			return true
		}
	}
	return false
}

// tronEdges is a Tron fixture of one contact: an amount in one direction, in the
// asset asset (usdtAssetRow, trxAssetRow) makes a row of.
func tronEdges(asset func(recv, sent string, nIn, nOut int) map[string]any, dir, addr, raw, aboveMin string) func() sources.Source {
	return func() sources.Source {
		row := asset(raw, "0", 1, 0)
		if dir == "out" {
			row = asset("0", raw, 0, 1)
		}
		return &fakeChain{assets: []map[string]any{row}, edges: []map[string]any{
			edgeRow(dir, addr, raw, aboveMin, raw, 1, [4]string{"1", "1", raw, aboveMin}, "aa")}}
	}
}

func ethEdges(price, dir, addr, raw, aboveMin string) func() sources.Source {
	return func() sources.Source {
		in, out, nIn, nOut := raw, "0", 1, 0
		if dir == "out" {
			in, out, nIn, nOut = "0", raw, 0, 1
		}
		return &fakeEthChain{price: price, assets: []map[string]any{ethNativeAssetRow(in, out, nIn, nOut)}, edges: []map[string]any{
			edgeRow(dir, addr, raw, aboveMin, raw, 1, [4]string{"1", "1", raw, aboveMin}, "0xaa")}}
	}
}

// btcDust is the Bitcoin sample at 1/20000 of its amounts: every part is worth
// less than the dust bar at the sample's price.
func btcDust() sources.Source {
	b := btcSampleChain()
	b.addrXfers = btcXfersRowM("0.00005000", "0.00005000", "2026-09-01 00:00:00", "2026-09-01 00:00:00", "2026-09-05 00:00:00", "2026-09-05 00:00:00")
	b.recvAgg = btcAggRowM("0.00005000", "0.00005000", 1, "2026-09-01 00:00:00", "2026-09-01 00:00:00", "2026-09-01 00:00:00", "2026-09-01 00:00:00")
	b.recvTx = []map[string]any{btcTxRowM(100, 5, "0.00005000", 1, "2026-09-01 00:00:00", "aa11recv")}
	b.spendAgg = btcAggRowM("0.00005000", "0.00005000", 1, "2026-09-05 00:00:00", "2026-09-05 00:00:00", "2026-09-05 00:00:00", "2026-09-05 00:00:00")
	b.spendTx = []map[string]any{btcTxRowM(200, 3, "0.00005000", 1, "2026-09-05 00:00:00", "")}
	b.inputs = map[btcTxKey][]map[string]any{{Block: 100, TxIndex: 5}: {
		btcPartRowM(100, 5, btcExch, "0.00003000", "0.00005000", ""), btcPartRowM(100, 5, btcPlain, "0.00002000", "0.00005000", "")}}
	b.outputs = map[btcTxKey][]map[string]any{{Block: 200, TxIndex: 3}: {
		btcPartRowM(200, 3, btcSanc, "0.00003500", "0.00005000", "bb22sent"), btcPartRowM(200, 3, btcTarget, "0.00001450", "0.00005000", "bb22sent")}}
	return b
}

// graphWith is the search graph of search_test.go with one of its addresses,
// given by pick, replaced by a listed one that carries no label.
func graphWith(t *testing.T, addr string, pick func(graph) string) (graph, func() sources.Source) {
	t.Helper()
	build := func() graph {
		g := newGraph(t)
		old := pick(g)
		for i := range g.chain.transfers {
			if g.chain.transfers[i].from == old {
				g.chain.transfers[i].from = addr
			}
			if g.chain.transfers[i].to == old {
				g.chain.transfers[i].to = addr
			}
		}
		for _, e := range g.chain.edges {
			if e["Counterparty"] == old {
				e["Counterparty"] = addr
			}
		}
		if n, ok := g.chain.readCost[old]; ok {
			delete(g.chain.readCost, old)
			g.chain.readCost[addr] = n
		}
		if n, ok := g.chain.granules[old]; ok {
			delete(g.chain.granules, old)
			g.chain.granules[addr] = n
		}
		delete(g.labels.rows, old)
		return g
	}
	g := build()
	return g, func() sources.Source { return build().chain }
}

func eqFixtures(t *testing.T) []eqFixture {
	addr := ofacSeven[0]
	var fs []eqFixture
	tron := func(name string, src func() sources.Source, p map[string]any, want ...string) {
		for _, view := range []string{"direct", "all"} {
			q := map[string]any{"view": view}
			maps.Copy(q, p)
			fs = append(fs, eqFixture{name: "tron, " + view + ", " + name, chain: "tron", target: at5Target, listed: addr, src: src, p: q, want: want})
		}
	}
	// Hop 1 on Tron.
	tron("received above min", tronEdges(usdtAssetRow, "in", addr, "4000000000", "4000000000"), nil, "direct_sanctions", "connection", "floor")
	tron("sent above min", tronEdges(usdtAssetRow, "out", addr, "4000000000", "4000000000"), nil, "direct_sanctions", "connection", "floor")
	tron("below min_amount_usd", tronEdges(usdtAssetRow, "in", addr, "50000000", "0"), nil, "direct_sanctions", "no connection", "no floor")
	tron("no USD price", tronEdges(trxAssetRow, "out", addr, "1000000000", "1000000000"), nil, "direct_sanctions", "connection", "no floor")
	tron("dust only", tronEdges(usdtAssetRow, "in", addr, "1000000", "0"), nil, "risky_dust", "no direct_sanctions", "no connection", "no floor")
	tron("another asset", func() sources.Source {
		c := contactChain(plainSender)
		c.other = []map[string]any{edgeRow("out", addr, "500", "500", "500", 9, [4]string{"1", "9", "500", "500"}, "ff")}
		return c
	}, nil, "other_asset_direct_risk", "no direct_sanctions", "no connection", "no floor")
	both := func() sources.Source {
		return &fakeChain{assets: []map[string]any{usdtAssetRow("4000000000", "3000000000", 1, 1)}, edges: []map[string]any{
			edgeRow("in", addr, "4000000000", "4000000000", "4000000000", 1, [4]string{"1", "1", "4000000000", "4000000000"}, "aa"),
			edgeRow("out", addr, "3000000000", "3000000000", "3000000000", 1, [4]string{"1", "1", "3000000000", "3000000000"}, "bb")}}
	}
	tron("both directions", both, nil, "direct_sanctions", "connection", "floor")
	tron("the direction asked for", both, map[string]any{"direction": "sent"}, "direct_sanctions", "connection", "floor")

	// With the address's other label rows.
	for _, c := range []struct {
		name   string
		rows   []map[string]any
		change func(*MethodConfig)
		want   []string
	}{
		{"the vendor's rows", vendorRows(), nil, []string{"direct_sanctions", "connection", "floor"}},
		{"an exchange label", []map[string]any{labelOf("cex-hot-wallet", "okx-hot-8", srcVerified)}, nil, []string{"direct_sanctions", "connection", "floor"}},
		{"an exchange label and a guarded row", []map[string]any{labelOf("cex-hot-wallet", "okx-hot-8", srcVerified), labelOf("money-laundering", "money-laundering", srcOnDemand)}, withExchangeGuard,
			[]string{"direct_sanctions", "connection", "floor"}},
		{"a community row", []map[string]any{labelOf("scam", "scam-somebody", "bitcoinabuse")}, nil, []string{"direct_sanctions", "connection", "floor"}},
		{"a vendor's sanctions label under another name", []map[string]any{labelOf("sanctioned-entity", "sanctioned-another-name", srcVerified)}, nil, []string{"direct_sanctions", "connection", "floor"}},
		{"an ofac label of its own", []map[string]any{ofacRow()}, nil, []string{"direct_sanctions", "floor"}},
		{"a seizure order", []map[string]any{labelOf("sanctioned-entity", "israeli-seizure-order-aso-1", "israel-nbctf")}, nil, []string{"direct_sanctions", "floor"}},
		{"an attribute-only row", []map[string]any{labelOf("contract", "contract", "vendor-x")}, nil, []string{"direct_sanctions", "connection", "floor"}},
	} {
		fs = append(fs, eqFixture{name: "tron, direct, with " + c.name, chain: "tron", target: at5Target, listed: addr,
			src: tronEdges(usdtAssetRow, "in", addr, "4000000000", "4000000000"), rows: c.rows, change: c.change, want: c.want,
			otherSources: c.name == "an ofac label of its own"})
	}

	// The same entity as the reported address: out of the score, the flag fires.
	for _, view := range []string{"direct", "all"} {
		fs = append(fs, eqFixture{name: "tron, " + view + ", the same entity as the reported address", chain: "tron", target: at5Target, listed: addr,
			src: tronEdges(usdtAssetRow, "in", addr, "4000000000", "4000000000"), p: map[string]any{"view": view},
			others: map[string][]map[string]any{at5Target: {ofacRow()}}, want: []string{"direct_sanctions", "same entity", "no floor"}})
	}

	// The search on Tron: the branch ends at the listed address, at every hop.
	for _, c := range []struct {
		name string
		pick func(graph) string
		want []string
	}{
		{"hop 1, an address the search would follow", func(g graph) string { return g.a }, []string{"direct_sanctions", "connection", "floor"}},
		{"hop 2, received", func(g graph) string { return g.l }, []string{"connection", "no direct_sanctions", "no floor"}},
		{"hop 2, received, a hub", func(g graph) string { return g.h }, []string{"connection", "no direct_sanctions", "no floor"}},
		{"hop 2, received, a branch too small to follow", func(g graph) string { return g.d }, []string{"connection", "no direct_sanctions", "no floor"}},
		{"hop 2, received, an address the search would follow", func(g graph) string { return g.n }, []string{"connection", "no direct_sanctions", "no floor"}},
		{"hop 2, sent", func(g graph) string { return g.x }, []string{"connection", "no direct_sanctions", "no floor"}},
		{"hop 3, received", func(g graph) string { return g.f }, []string{"connection", "no direct_sanctions", "no floor"}},
	} {
		g, src := graphWith(t, addr, c.pick)
		fs = append(fs, eqFixture{name: "tron, all, " + c.name, chain: "tron", target: g.target, listed: addr, src: src, others: g.labels.rows,
			p: map[string]any{"view": "all", "max_hops": 3, "min_amount_usd": 10.0}, want: c.want})
	}

	// Ethereum and Bitcoin: view all runs the direct view there, so there is no
	// hop 2, and Bitcoin has no other asset.
	const ethListed = "0xabcdef0000000000000000000000000000000001"
	for _, view := range []string{"direct", "all"} {
		eth := func(name string, src func() sources.Source, want ...string) {
			fs = append(fs, eqFixture{name: "ethereum, " + view + ", " + name, chain: "ethereum", target: ethTarget, listed: ethListed, src: src,
				p: map[string]any{"view": view}, want: want})
		}
		eth("received above min", ethEdges("2500", "in", ethListed, "2000000000000000000", "2000000000000000000"), "direct_sanctions", "connection", "floor")
		eth("sent above min", ethEdges("2500", "out", ethListed, "2000000000000000000", "2000000000000000000"), "direct_sanctions", "connection", "floor")
		eth("below min_amount_usd", ethEdges("2500", "in", ethListed, "20000000000000000", "0"), "direct_sanctions", "no connection", "no floor")
		eth("no USD price", ethEdges("", "in", ethListed, "2000000000000000000", "2000000000000000000"), "direct_sanctions", "connection", "no floor")
		eth("dust only", ethEdges("2500", "in", ethListed, "1000000000000000", "0"), "risky_dust", "no direct_sanctions", "no connection", "no floor")
		eth("another asset", func() sources.Source {
			e := ethEdges("2500", "in", ethPlain, "2000000000000000000", "2000000000000000000")().(*fakeEthChain)
			e.other = []map[string]any{edgeRow("out", ethListed, "500", "500", "500", 9, [4]string{"1", "9", "500", "500"}, "ff")}
			return e
		}, "other_asset_direct_risk", "no direct_sanctions", "no connection", "no floor")

		btc := func(name, listed string, src func() sources.Source, p map[string]any, want ...string) {
			q := map[string]any{"view": view}
			maps.Copy(q, p)
			fs = append(fs, eqFixture{name: "bitcoin, " + view + ", " + name, chain: "bitcoin", target: btcTarget, listed: listed, src: src, p: q, want: want})
		}
		sample := func() sources.Source { return btcSampleChain() }
		btc("received above min", btcPlain, sample, nil, "direct_sanctions", "connection", "floor")
		btc("sent above min", btcSanc, sample, nil, "direct_sanctions", "connection", "floor")
		btc("below min_amount_usd", btcPlain, sample, map[string]any{"min_amount_usd": 1e9}, "direct_sanctions", "no connection", "no floor")
		btc("no USD price", btcPlain, func() sources.Source { b := btcSampleChain(); b.price = ""; return b }, nil, "direct_sanctions", "connection", "no floor")
		btc("dust only", btcPlain, btcDust, nil, "risky_dust", "no direct_sanctions", "no connection", "no floor")
	}
	return fs
}

// TestSanctionsListEqualsLabel: field for field, a list match and an ofac label
// row give the same report.
func TestSanctionsListEqualsLabel(t *testing.T) {
	for _, f := range eqFixtures(t) {
		t.Run(f.name, func(t *testing.T) {
			list, label, none := eqRun(t, f, true, false), eqRun(t, f, false, true), eqRun(t, f, false, false)
			for _, w := range f.want {
				if !eqHas(list, w) {
					t.Errorf("the list report lacks %q: score %v, connections %v, flags %v", w, list["score"].(map[string]any)["value"], list["connections"], list["flags"])
				}
			}
			a, b := eqNormal(t, list), eqNormal(t, label)
			if f.otherSources {
				for _, out := range []map[string]any{a, b} {
					for _, c := range out["connections"].([]any) {
						delete(c.(map[string]any), "other_sources")
					}
				}
			}
			for _, d := range eqDiff(a, b) {
				t.Errorf("the reports differ in %s", d)
			}
			if f.rows == nil && len(eqDiff(a, eqNormal(t, none))) == 0 {
				t.Errorf("the list changes nothing here, the equality proves nothing")
			}
		})
	}
}

// TestSanctionsListSubjectEqualsLabel: the reported address on a list gives the
// report it has with an ofac label of its own, one flag and one term of the
// score more. The flag shows in flags_status, and in the exposure line when
// nothing else was found. The label does not set the term.
func TestSanctionsListSubjectEqualsLabel(t *testing.T) {
	for _, f := range []eqFixture{
		{name: "tron, an unlabelled counterparty", chain: "tron", target: at5Target, src: func() sources.Source { return contactChain(plainSender) }},
		{name: "tron, all", chain: "tron", target: at5Target, src: func() sources.Source { return contactChain(plainSender) }, p: map[string]any{"view": "all"}},
		{name: "tron, a counterparty of the same entity", chain: "tron", target: at5Target, src: func() sources.Source { return contactChain(plainSender) },
			others: map[string][]map[string]any{plainSender: {ofacRow()}}},
		{name: "tron, a counterparty of another sanctioned entity", chain: "tron", target: at5Target, src: func() sources.Source { return contactChain(plainSender) },
			others: map[string][]map[string]any{plainSender: {labelOf("sanctioned-entity", "sanctioned-xinbi-guarantee", "ofac")}}},
		{name: "tron, with labels of its own", chain: "tron", target: at5Target, src: func() sources.Source { return contactChain(plainSender) },
			rows: []map[string]any{labelOf("cex-hot-wallet", "okx-hot-8", srcVerified), labelOf("contract", "contract", "vendor-x")}},
		{name: "ethereum", chain: "ethereum", target: ethTarget, src: ethEdges("2500", "in", ethPlain, "2000000000000000000", "2000000000000000000")},
		{name: "bitcoin", chain: "bitcoin", target: btcTarget, src: func() sources.Source { return btcSampleChain() }},
	} {
		t.Run(f.name, func(t *testing.T) {
			f.listed = f.target
			list, label := eqRun(t, f, true, false), eqRun(t, f, false, true)
			self := 0
			flags := []any{}
			for _, x := range list["flags"].([]any) {
				if x.(map[string]any)["detail"].(map[string]any)["direction"] == "self" {
					self++
					continue
				}
				flags = append(flags, x)
			}
			if self != 1 {
				t.Errorf("%d flags about the address itself, want 1: %v", self, list["flags"])
			}
			list["flags"] = flags
			ls, as := list["score"].(map[string]any), label["score"].(map[string]any)
			if _, ok := as["own_listing"]; ok || ls["own_listing"] != float64(100) || ls["value"] != float64(100) {
				t.Errorf("the score of a listed address %v, of a labelled one %v", ls, as)
			}
			for _, out := range []map[string]any{list, label} {
				for _, k := range []string{"value", "own_listing", "formula"} {
					delete(out["score"].(map[string]any), k)
				}
				delete(out["at_a_glance"].(map[string]any), "score")
			}
			for _, out := range []map[string]any{list, label} {
				delete(out["params"].(map[string]any)["flags_status"].(map[string]any), "direct_sanctions")
				delete(out["at_a_glance"].(map[string]any)["flags_status"].(map[string]any), "direct_sanctions")
				if out["exposure"] == noExposure || out["exposure"] == noExposureFlagged {
					out["exposure"] = "none"
				}
			}
			for _, d := range eqDiff(eqNormal(t, list), eqNormal(t, label)) {
				t.Errorf("the reports differ in %s", d)
			}
		})
	}
}
