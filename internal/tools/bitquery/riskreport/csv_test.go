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
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/googleapis/mcp-toolbox/internal/server"
	"github.com/googleapis/mcp-toolbox/internal/testutils"
	"github.com/googleapis/mcp-toolbox/internal/tools"
	"github.com/googleapis/mcp-toolbox/internal/util/parameters"
)

// invokePinned runs a report with a fixed past end of the window, so the text is
// the same on every run.
func invokePinned(t *testing.T, tool Tool, chain *fakeChain, p map[string]any) any {
	t.Helper()
	pv := append(mustParams(t, tool, p), parameters.ParamValue{Name: "before_time", Value: "2026-10-01"})
	res, err := tool.Invoke(context.Background(), chain, pv, "")
	if err != nil {
		t.Fatalf("Invoke(%v): %v", p, err)
	}
	return res
}

// invokeCSV returns the document of a report in format csv.
func invokeCSV(t *testing.T, tool Tool, chain *fakeChain, p map[string]any) string {
	t.Helper()
	p["format"] = "csv"
	items, structured := tools.SplitResult(invokePinned(t, tool, chain, p))
	if structured != nil || len(items) != 1 {
		t.Fatalf("csv returned %d items and structured %v, want one item and none", len(items), structured)
	}
	// A tools.TextResult is sent verbatim; a plain string would be JSON-encoded.
	tr, ok := items[0].(tools.TextResult)
	if !ok {
		t.Fatalf("csv item is %T, want tools.TextResult", items[0])
	}
	return tr.Text
}

// readCSV reads a document back with a CSV reader: the header block as an
// ordered list of (field, value), the columns and the data rows under them.
func readCSV(t *testing.T, doc string) (head [][]string, columns []string, rows [][]string) {
	t.Helper()
	r := csv.NewReader(strings.NewReader(doc))
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil {
		t.Fatalf("the document is not CSV: %v\n%s", err, doc)
	}
	for _, rec := range recs {
		switch {
		case columns != nil:
			if len(rec) != 8 {
				t.Errorf("data row with %d fields, want 8: %q", len(rec), rec)
			}
			rows = append(rows, rec)
		case rec[0] == "Entity":
			columns = rec
		default:
			if len(rec) != 2 {
				t.Errorf("header line with %d fields, want 2: %q", len(rec), rec)
			}
			head = append(head, rec)
		}
	}
	if columns == nil {
		t.Fatalf("no column header:\n%s", doc)
	}
	return head, columns, rows
}

func headValue(t *testing.T, head [][]string, field string) string {
	t.Helper()
	for _, h := range head {
		if h[0] == field {
			return h[1]
		}
	}
	t.Fatalf("no header line %q: %q", field, head)
	return ""
}

// csvFixture is a direct-view report with every kind of row: a sanctioned
// counterparty on both sides, two labels that a spreadsheet would run as
// formulas (one with commas and quotes), the target's own entity, an unnamed
// counterparty, and 34 received from counterparties past the listing limit.
func csvFixture(t *testing.T) (*fakeChain, *fakeLabels) {
	t.Helper()
	casino, bot, own := synth(t, "Cas", 1), synth(t, "Bot", 1), synth(t, "Sam", 1)
	in := [4]string{"5", "5", "90400000000", "90400000000"}
	out := [4]string{"3", "3", "3918000000", "3918000000"}
	chain := &fakeChain{
		assets: []map[string]any{usdtAssetRow("90400000000", "3918000000", 5, 3)},
		edges: []map[string]any{
			edgeRow("in", at5Xinbi, "88866000000", "88866000000", "88866000000", 1, in, "07e48307"),
			edgeRow("in", plainSender, "1000000000", "1000000000", "1000000000", 1, in, "aa11"),
			edgeRow("in", casino, "500000000", "500000000", "500000000", 1, in, "cc33"),
			edgeRow("out", at5Xinbi, "2968000000", "2968000000", "2968000000", 1, out, "50a4da05"),
			edgeRow("out", own, "700000000", "700000000", "700000000", 1, out, "dd44"),
			edgeRow("out", bot, "250000000", "250000000", "250000000", 1, out, "ee55"),
		},
	}
	label := func(typ, value, source string) map[string]any {
		return map[string]any{"label_type": typ, "label_value": value, "source": source, "recorded_at": "2026-01-01 00:00:00"}
	}
	return chain, &fakeLabels{rows: map[string][]map[string]any{
		at5Target: {label("custodian", "myexchange", "vendor-x")},
		at5Xinbi:  {label("sanctioned-entity", "sanctioned-xinbi-guarantee", "ofac")},
		casino:    {label("gambling", `=HYPERLINK("http://x","a"),b`, "vendor-x")},
		bot:       {label("cex-hot-wallet", "@well_walletbot", "vendor-x")},
		own:       {label("custodian", "myexchange", "vendor-x")},
	}}
}

// AT9: the header block, the eight columns, one row per connection and unnamed
// address in the order of the json report, and the rest of the unattributed
// amount in a row of its own.
func TestCSVGolden(t *testing.T) {
	chain, labels := csvFixture(t)
	got := invokeCSV(t, newTestTool(t, chain, labels), chain, map[string]any{"chain": "tron", "address": at5Target})
	// A raw string holds no carriage return, whatever the checkout's line ends.
	want := `Address,TDNbVbjmT4seJMfGUg37Zf3PYj2NvNxodf
Owner,myexchange
"Risk score, %",100
Status,complete; view direct; flags found: direct_sanctions
First activity,2026-08-01 00:00:00
Last activity,2026-09-08 08:00:03
"Balance, USDT",86482.000000
"Received, USDT",90400.000000
"Sent, USDT",3918.000000
Number of txs,8
Period,whole history to 2026-10-01T00:00:00Z
Asset,USDT (TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t)

Entity,Type,Subtype,"Received, USDT","Shortest path, hops","Sent, USDT","Shortest path, hops",Evidence tx
xinbi-guarantee,Sanctions,,88866.000000,1,2968.000000,1,07e48307
myexchange,Online Wallet,Same entity (not scored),0.000000,,700.000000,1,dd44
"'=HYPERLINK(""http://x"",""a""),b",Gambling,,500.000000,1,0.000000,,cc33
'@well_walletbot,Exchange (licence unknown),,0.000000,,250.000000,1,ee55
TUrdaveFV4bnTgLxSDkttBMvKSTt36e1A8,Unnamed,,1000.000000,1,0.000000,,aa11
Other unattributed,Unattributed,,34.000000,,0.000000,,
`
	if got != want {
		t.Errorf("csv:\n%s\nwant:\n%s", got, want)
	}
}

// csvMatchesJSON checks a document against the json report of the same call:
// the same rows in the same order with the same figures, and each amount column
// adding up to that direction's connections and unattributed amount.
func csvMatchesJSON(t *testing.T, doc string, j map[string]any) (rows [][]string) {
	t.Helper()
	head, columns, rows := readCSV(t, doc)
	sum := j["summary"].(map[string]any)
	for field, want := range map[string]any{"Address": sum["address"], "First activity": sum["first_activity"], "Last activity": sum["last_activity"],
		"Balance, USDT": sum["balance"], "Received, USDT": sum["received"], "Sent, USDT": sum["sent"], "Number of txs": sum["tx_count"],
		"Risk score, %": j["score"].(map[string]any)["value"]} {
		if got := headValue(t, head, field); got != fmt.Sprint(want) {
			t.Errorf("%s = %q, json has %v", field, got, want)
		}
	}
	var fields []string
	for _, h := range head {
		fields = append(fields, h[0])
	}
	if want := []string{"Address", "Owner", "Risk score, %", "Status", "First activity", "Last activity", "Balance, USDT", "Received, USDT",
		"Sent, USDT", "Number of txs", "Period", "Asset"}; !slices.Equal(fields, want) {
		t.Errorf("header block = %q, want %q", fields, want)
	}
	if want := []string{"Entity", "Type", "Subtype", "Received, USDT", "Shortest path, hops", "Sent, USDT", "Shortest path, hops", "Evidence tx"}; !slices.Equal(columns, want) {
		t.Errorf("columns = %q", columns)
	}
	cell := func(v any) string {
		if v == nil {
			return ""
		}
		return fmt.Sprint(v)
	}
	var want [][]string
	add := func(entity, typ, subtype any, m map[string]any) {
		ev := ""
		if p, _ := m["evidence_path"].([]any); len(p) > 0 {
			ev = p[0].(string)
		}
		want = append(want, []string{cell(entity), cell(typ), cell(subtype), cell(m["received"]), cell(m["received_shortest_hops"]), cell(m["sent"]),
			cell(m["sent_shortest_hops"]), ev})
	}
	for _, c := range j["connections"].([]any) {
		m := c.(map[string]any)
		add(m["entity"], m["entity_type"], m["subtype"], m)
	}
	for _, u := range j["unnamed_connections"].([]any) {
		m := u.(map[string]any)
		add(m["address"], "Unnamed", m["cut"], m)
	}
	if len(rows) < len(want) {
		t.Fatalf("%d rows, json has %d connections and unnamed rows", len(rows), len(want))
	}
	for i, w := range want {
		if !slices.Equal(rows[i], w) {
			t.Errorf("row %d = %q\n          want %q", i, rows[i], w)
		}
	}
	for _, d := range []struct {
		name string
		col  int
	}{{"received", 3}, {"sent", 5}} {
		got, total := new(big.Int), new(big.Int)
		for _, r := range rows {
			got.Add(got, usdtRaw(t, r[d.col]))
		}
		for _, c := range j["connections"].([]any) {
			total.Add(total, rawOf(t, c.(map[string]any)[d.name]))
		}
		if u, ok := j["unattributed"].(map[string]any)[d.name]; ok {
			total.Add(total, rawOf(t, u))
		}
		if got.Cmp(total) != 0 {
			t.Errorf("the %s column adds up to %s, connections and unattributed to %s", d.name, got, total)
		}
	}
	return rows
}

// View all: the rows of the search, with the hops and the reason each unnamed
// branch ended, and the amounts that have no address of their own (dust, cycles)
// in the last row. One direction alone reads the same way.
func TestCSVMatchesJSON(t *testing.T) {
	for _, tc := range []struct {
		name        string
		p           map[string]any
		limit       int // limit, and unnamed_limit for json (0: their defaults)
		status      string
		more, other bool
	}{
		{name: "all", p: map[string]any{"view": "all", "max_hops": 3}, status: "complete; view all, 3 hops reached", other: true},
		{name: "all, unnamed rows past the limit", p: map[string]any{"view": "all", "max_hops": 3}, limit: 2, more: true, other: true},
		{name: "all, received", p: map[string]any{"view": "all", "max_hops": 3, "direction": "received"}, status: "complete; view all, 3 hops reached; direction received", other: true},
		{name: "direct", p: map[string]any{"view": "direct"}, status: "complete; view direct; no exposure found in our labels"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(format string) (string, map[string]any) {
				g := newGraph(t)
				tool := newTestToolWith(t, g.chain, g.labels, func(mc *MethodConfig) {
					if tc.limit > 0 {
						mc.Thresholds.UnnamedLimit = tc.limit
					}
				})
				p := map[string]any{"chain": "tron", "address": g.target, "min_amount_usd": 10.0}
				for k, v := range tc.p {
					p[k] = v
				}
				if tc.limit > 0 {
					p["limit"] = tc.limit
				}
				if format == "csv" {
					return invokeCSV(t, tool, g.chain, p), nil
				}
				return "", decode(t, invokePinned(t, tool, g.chain, p))
			}
			doc, _ := run("csv")
			_, j := run("json")
			rows := csvMatchesJSON(t, doc, j)
			head, _, _ := readCSV(t, doc)
			if s := headValue(t, head, "Status"); tc.status != "" && s != tc.status {
				t.Errorf("Status = %q, want %q", s, tc.status)
			}
			var more, other []string
			for _, r := range rows {
				switch {
				case strings.HasPrefix(r[0], "and "):
					more = r
				case r[0] == "Other unattributed":
					other = r
				}
			}
			if (more != nil) != tc.more || (other != nil) != tc.other {
				t.Errorf("summed rows: %q and %q\n%s", more, other, doc)
			}
			if m, ok := j["unnamed_more"].(map[string]any); ok {
				if want := []string{fmt.Sprintf("and %v more", m["addresses"]), "Unnamed", "Not listed", m["received"].(string), "", m["sent"].(string), "", ""}; !slices.Equal(more, want) {
					t.Errorf("more row = %q, want %q", more, want)
				}
			}
			t.Logf("\n%s", doc)
		})
	}
}

// manyUnnamed is a direct-view report with one labelled connection and n unnamed
// counterparties, every second one on the sent side. Each direction's total is 7
// more than its counterparties hold (those that were not looked up), so the
// document also has its last row.
func manyUnnamed(t *testing.T, n int) (*fakeChain, *fakeLabels) {
	t.Helper()
	const unit = 1_000_000
	type edge struct {
		dir, addr string
		raw       int64
	}
	edges := []edge{{"in", at5Xinbi, 88866 * unit}}
	for i := 1; i <= n; i++ {
		dir := "in"
		if i%2 == 0 {
			dir = "out"
		}
		edges = append(edges, edge{dir, synth(t, "Cp", i), int64(1000+i) * unit})
	}
	totals := map[string]int64{"in": 7 * unit, "out": 7 * unit}
	counts := map[string]int{}
	for _, e := range edges {
		totals[e.dir] += e.raw
		counts[e.dir]++
	}
	chain := &fakeChain{assets: []map[string]any{usdtAssetRow(fmt.Sprint(totals["in"]), fmt.Sprint(totals["out"]), counts["in"], counts["out"])}}
	for i, e := range edges {
		raw, total, count := fmt.Sprint(e.raw), fmt.Sprint(totals[e.dir]), fmt.Sprint(counts[e.dir])
		chain.edges = append(chain.edges, edgeRow(e.dir, e.addr, raw, raw, raw, 1, [4]string{count, count, total, total}, fmt.Sprintf("%064x", i)))
	}
	return chain, &fakeLabels{rows: map[string][]map[string]any{
		at5Xinbi: {{"label_type": "gambling", "label_value": "casino", "source": "vendor-x", "recorded_at": "2026-01-01 00:00:00"}},
	}}
}

// unnamedAddresses splits the unnamed rows of a document into the listed
// addresses and the summed row (nil when there is none).
func unnamedAddresses(rows [][]string) (listed [][]string, more []string) {
	for _, r := range rows {
		switch {
		case r[1] != "Unnamed":
		case r[2] == "Not listed":
			more = r
		default:
			listed = append(listed, r)
		}
	}
	return listed, more
}

// reportText is a report as its caller reads it: the document, or the json
// object without the figures that are the run's own clock.
func reportText(t *testing.T, res any) string {
	t.Helper()
	rep, ok := res.(*reportOut)
	if !ok {
		items, structured := tools.SplitResult(res)
		if structured != nil || len(items) != 1 {
			t.Fatalf("%d items and structured %v, want one item and none", len(items), structured)
		}
		return items[0].(tools.TextResult).Text
	}
	rep.TimingMS, rep.Params.GeneratedAt = 0, ""
	for i := range rep.Cost.Detail {
		rep.Cost.Detail[i].ElapsedMS = 0
	}
	b, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The document lists the limit largest unnamed addresses, 600 without one, and
// sums the rest: at every limit listed and summed are the whole unattributed
// amount, and with the connections each column is the whole direction.
func TestCSVLimit(t *testing.T) {
	const unnamed = 700
	p := func() map[string]any { return map[string]any{"chain": "tron", "address": at5Target} }
	jc, jl := manyUnnamed(t, unnamed)
	j := decode(t, invokePinned(t, newTestTool(t, jc, jl), jc, p()))
	for _, tc := range []struct {
		name   string
		limit  any // nil: not given
		listed int
	}{
		{"default", nil, 600},
		{"1", 1, 1},
		{"one less than all", unnamed - 1, unnamed - 1},
		{"exactly all", unnamed, unnamed},
		{"10000", 10000, unnamed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain, labels := manyUnnamed(t, unnamed)
			args := p()
			if tc.limit != nil {
				args["limit"] = tc.limit
			}
			_, _, rows := readCSV(t, invokeCSV(t, newTestTool(t, chain, labels), chain, args))
			if n := len(chain.statements); n != 2 {
				t.Errorf("%d statements, want 2 (the limit costs none)", n)
			}
			listed, more := unnamedAddresses(rows)
			if len(listed) != tc.listed {
				t.Fatalf("%d unnamed addresses listed, want %d", len(listed), tc.listed)
			}
			// The amounts are distinct, and the largest is the last one built.
			for i, r := range listed {
				if want := synth(t, "Cp", unnamed-i); r[0] != want {
					t.Fatalf("unnamed row %d is %s, want %s (largest first)", i, r[0], want)
				}
			}
			switch rest := unnamed - tc.listed; {
			case rest == 0 && more != nil:
				t.Errorf("a summed row with nothing to sum: %q", more)
			case rest > 0 && (more == nil || more[0] != fmt.Sprintf("and %d more", rest)):
				t.Errorf("summed row = %q, want and %d more", more, rest)
			}
			// The last row is what no unnamed row holds, so it would also hide an
			// amount the summed row lost: it is 7 on each side at every limit.
			if last := rows[len(rows)-1]; !slices.Equal(last, []string{"Other unattributed", "Unattributed", "", "7.000000", "", "7.000000", "", ""}) {
				t.Errorf("last row = %q, want 7 unattributed on each side", last)
			}
			for _, d := range []struct {
				name string
				col  int
			}{{"received", 3}, {"sent", 5}} {
				unattributed, whole := new(big.Int), new(big.Int)
				for _, r := range rows {
					whole.Add(whole, usdtRaw(t, r[d.col]))
					if r[1] == "Unnamed" || r[1] == "Unattributed" {
						unattributed.Add(unattributed, usdtRaw(t, r[d.col]))
					}
				}
				want := rawOf(t, j["unattributed"].(map[string]any)[d.name])
				if unattributed.Cmp(want) != 0 {
					t.Errorf("%s: listed and summed = %s, unattributed = %s", d.name, unattributed, want)
				}
				total := new(big.Int).Set(want)
				for _, c := range j["connections"].([]any) {
					total.Add(total, rawOf(t, c.(map[string]any)[d.name]))
				}
				if whole.Cmp(total) != 0 {
					t.Errorf("the %s column adds up to %s, want %s", d.name, whole, total)
				}
			}
		})
	}
}

// limit is for the document only: json (and markdown) are the same bytes with
// and without it, and json keeps its own threshold, unnamed_limit.
func TestCSVLimitLeavesOtherFormats(t *testing.T) {
	const unnamed = 700
	for _, format := range []string{"json", "markdown"} {
		run := func(limit any) string {
			chain, labels := manyUnnamed(t, unnamed)
			args := map[string]any{"chain": "tron", "address": at5Target, "format": format}
			if limit != nil {
				args["limit"] = limit
			}
			res := invokePinned(t, newTestTool(t, chain, labels), chain, args)
			if rep, ok := res.(*reportOut); ok {
				if n := len(rep.UnnamedConnections); n != 50 || rep.UnnamedMore == nil || rep.UnnamedMore.Addresses != unnamed-50 {
					t.Errorf("%s, limit %v: %d unnamed rows and %+v more, want 50 and %d", format, limit, n, rep.UnnamedMore, unnamed-50)
				}
			}
			return reportText(t, res)
		}
		without := run(nil)
		for _, limit := range []int{1, 600, 10000} {
			if with := run(limit); with != without {
				t.Errorf("%s differs with limit %d: %d bytes against %d", format, limit, len(with), len(without))
			}
		}
	}
	// And the threshold moves json, not the document.
	chain, labels := manyUnnamed(t, unnamed)
	tool := newTestToolWith(t, chain, labels, func(mc *MethodConfig) { mc.Thresholds.UnnamedLimit = 3 })
	if rep := invokePinned(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}).(*reportOut); len(rep.UnnamedConnections) != 3 {
		t.Errorf("unnamed_limit 3: json lists %d unnamed rows", len(rep.UnnamedConnections))
	}
	_, _, rows := readCSV(t, invokeCSV(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))
	if listed, _ := unnamedAddresses(rows); len(listed) != 600 {
		t.Errorf("unnamed_limit 3: csv lists %d unnamed rows, want 600", len(listed))
	}
}

// A limit outside 1 to 10000 is refused before any statement, in every format,
// with one text that does not hold the value.
func TestCSVLimitRefused(t *testing.T) {
	const want = "limit must be a whole number from 1 to 10000"
	for _, format := range []string{"csv", "json", "markdown"} {
		for _, limit := range []int{0, -1, 10001} {
			chain, labels := manyUnnamed(t, 1)
			tool := newTestTool(t, chain, labels)
			_, err := tool.Invoke(context.Background(), chain, mustParams(t, tool, map[string]any{"chain": "tron", "address": at5Target, "format": format, "limit": limit}), "")
			if err == nil || err.Error() != want {
				t.Errorf("%s, limit %d: error %v, want %q", format, limit, err, want)
			}
			if n := len(chain.statements); n != 0 {
				t.Errorf("%s, limit %d: a refused call ran %d statements", format, limit, n)
			}
		}
	}
	chain, labels := manyUnnamed(t, 1)
	tool := newTestTool(t, chain, labels)
	for _, v := range []any{1.5, math.NaN(), math.Inf(1), "5", "LEAKME"} {
		if _, err := tool.parse(map[string]any{"chain": "tron", "address": at5Target, "limit": v}); err == nil || err.Error() != want {
			t.Errorf("limit %v: error %v, want %q", v, err, want)
		}
	}
}

// The tool's configuration, through the server's strict decoder: without the
// parameter it loads as before and the document takes the default; with it, the
// limit of a call reaches the document.
func TestCSVLimitConfig(t *testing.T) {
	ctx, err := testutils.ContextWithNewLogger()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/tool.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// A checkout may give the file CRLF line ends; the edit below works on LF.
	without := strings.ReplaceAll(string(raw), "\r\n", "\n")
	const anchor = "  - name: after_time\n"
	// The block of the tool's configuration, at this file's indentation.
	const block = `  - name: limit
    type: integer
    description: How many unnamed addresses format csv lists, largest first; the rest are summed in one row, so the totals stay whole. Default 600. At most 10000. It changes nothing in markdown and json.
    default: 600
    minValue: 1
    maxValue: 10000
`
	with := strings.Replace(without, anchor, block+anchor, 1)
	if with == without {
		t.Fatal("the fixture no longer holds the line this test edits")
	}
	const unnamed = 700
	for _, tc := range []struct {
		name, yaml string
		limit      any // nil: not passed
		listed     int
	}{
		{"not declared", without, nil, 600},
		{"not declared, passed", without, 2, 600},
		{"declared, not passed", with, nil, 600},
		{"declared, passed", with, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, toolCfgs, _, _, err := server.UnmarshalPrimitiveConfig(ctx, []byte(tc.yaml))
			if err != nil {
				t.Fatalf("unable to unmarshal: %s", err)
			}
			chain, labels := manyUnnamed(t, unnamed)
			tool, err := toolCfgs["address_risk_report"].Initialize(tools.WithSourceLookup(ctx, tools.SourceMap{"tron-src": chain, "labels-src": labels}))
			if err != nil {
				t.Fatalf("Initialize: %v", err)
			}
			args := map[string]any{"chain": "tron", "address": at5Target}
			if tc.limit != nil {
				args["limit"] = tc.limit
			}
			_, _, rows := readCSV(t, invokeCSV(t, tool.(Tool), chain, args))
			if listed, _ := unnamedAddresses(rows); len(listed) != tc.listed {
				t.Errorf("%d unnamed addresses listed, want %d", len(listed), tc.listed)
			}
		})
	}
}

// csvRep is a small hand-built report.
func csvRep() *reportOut {
	return &reportOut{
		Summary: summaryOut{Chain: "tron", Address: at5Target, Asset: assetOut{Asset: usdtContract, Symbol: "USDT", Contract: usdtContract, Decimals: 6},
			Received: "1000.000000", Sent: "0.000000", Balance: "1000.000000", TxCount: 1, FirstActivity: "2026-08-01 00:00:00", LastActivity: "2026-08-02 00:00:00"},
		Score:        scoreOut{Value: 43.4, TopDrivers: []driver{{EntityType: "Unattributed"}}},
		Unattributed: map[string]string{"received": "0.000000", "sent": "0.000000"},
		Params: paramsOut{View: "direct", Direction: "both", Complete: true, MinAmountUSD: 100, DataAsOf: "2026-10-01T00:00:00Z",
			USDConversion: "constant: 1 USDT = 1 USD", Window: map[string]string{"before_time": "2026-10-01T00:00:00Z"}},
	}
}

// What a file read away from the call must not hide: a search that was cut, no
// labelled exposure, no scored flow, a window, a capped transaction list. And a
// negative figure stays a number.
func TestCSVHeader(t *testing.T) {
	for _, tc := range []struct {
		name, field, want string
		change            func(*reportOut)
	}{
		{"score", "Risk score, %", "43.4", func(*reportOut) {}},
		{"no owner", "Owner", "", func(*reportOut) {}},
		{"partial", "Status", "partial; view all, 2 hops reached", func(r *reportOut) { r.Params.Complete, r.Params.View, r.Params.MaxHopsReached = false, "all", 2 }},
		{"one hop", "Status", "complete; view all, 1 hop reached", func(r *reportOut) { r.Params.View, r.Params.MaxHopsReached = "all", 1 }},
		{"no exposure", "Status", "complete; view direct; no exposure found in our labels", func(r *reportOut) { r.Exposure = noExposure }},
		{"no exposure, flags", "Status", "complete; view direct; no labelled exposure in the scored flow; flags found: poisoning, pass_through", func(r *reportOut) {
			r.Exposure = noExposureFlagged
			r.Params.FlagsStatus = map[string]string{"pass_through": "found", "poisoning": "found", "risky_dust": "not_found", "frozen": "not_evaluated"}
		}},
		{"no scored flow", "Status", "complete; view direct; all transfers are at or below min_amount_usd (100 USD), so no flow was scored", func(r *reportOut) {
			r.Exposure, r.Score = noExposure, scoreOut{TopDrivers: []driver{}}
		}},
		{"whole history", "Period", "whole history to 2026-10-01T00:00:00Z", func(*reportOut) {}},
		{"window", "Period", "2026-09-01T00:00:00Z to 2026-10-01T00:00:00Z; the balance is over the whole history to its end", func(r *reportOut) { r.Params.Window["after_time"] = "2026-09-01T00:00:00Z" }},
		{"txs", "Number of txs", "1", func(*reportOut) {}},
		{"capped txs", "Number of txs", "at least 1", func(r *reportOut) { r.Summary.Asset.TransfersCapped = true }},
		{"negative balance", "Balance, USDT", "-5.000000", func(r *reportOut) { r.Summary.Balance = "-5.000000" }},
		{"native asset", "Asset", "TRX", func(r *reportOut) { r.Summary.Asset = assetOut{Asset: "TRX", Symbol: "TRX", Decimals: 6} }},
		{"owner is a label", "Owner", "'+evil", func(r *reportOut) { r.Summary.Labels.Owner = "+evil" }},
		{"symbol is on-chain text", "Asset", `'=cmd|"x" (` + usdtContract + ")", func(r *reportOut) { r.Summary.Asset.Symbol = `=cmd|"x"` }},
		{"asset without a symbol", "Received, trc10:1002000", "1000.000000", func(r *reportOut) { r.Summary.Asset = assetOut{Asset: "trc10:1002000", Decimals: 6} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := csvRep()
			tc.change(rep)
			head, _, _ := readCSV(t, csvReport(rep))
			if got := headValue(t, head, tc.field); got != tc.want {
				t.Errorf("%s = %q, want %q", tc.field, got, tc.want)
			}
		})
	}
}

// A label or a token symbol never starts a formula, in a spreadsheet that
// splits on commas or on semicolons, and never forges a line or a column.
func TestCSVTextIsInert(t *testing.T) {
	for in, want := range map[string]string{
		"binance":               "binance",
		"well-wallet = old":     "well-wallet = old",
		"":                      "",
		"=1+1":                  "'=1+1",
		"+1":                    "'+1",
		"-1":                    "'-1",
		"@SUM(A1)":              "'@SUM(A1)",
		"\t=1":                  " '=1",
		"\r=1":                  " '=1",
		"  =1":                  "  '=1",
		"\uff1d1":               "'\uff1d1",
		`"=1"`:                  `"'=1"`,
		"a;=1":                  "a;'=1",
		`a; "=1"`:               `a; "'=1"`,
		"a\nTfake,Unnamed,,1,1": "a Tfake,Unnamed,,1,1",
		"a\r\n=1":               "a  =1",
		"a\x00b":                "a b",
	} {
		if got := csvText(in); got != want {
			t.Errorf("csvText(%q) = %q, want %q", in, got, want)
		}
	}

	rep := csvRep()
	hostile := "=x,\"y\"\n;@z"
	rep.Connections = []connectionOut{{Entity: hostile, EntityType: hostile, Subtype: hostile, Received: "1.000000", Sent: "0.000000", ReceivedHops: intPtr(1), EvidencePath: []string{hostile}}}
	rep.UnnamedConnections = []unnamedOut{{Address: hostile, Received: "2.000000", Sent: "0.000000", Cut: hostile, EvidencePath: []string{}}}
	doc := csvReport(rep)
	_, _, rows := readCSV(t, doc)
	const inert = `'=x,"y" ;'@z`
	for i, w := range [][]string{{inert, inert, inert, "1.000000", "1", "0.000000", "", inert}, {inert, "Unnamed", inert, "2.000000", "", "0.000000", "", ""}} {
		if len(rows) != 2 || !slices.Equal(rows[i], w) {
			t.Fatalf("rows = %q, want row %d %q", rows, i, w)
		}
	}
	if n := strings.Count(doc, "\n"); n != 16 {
		t.Errorf("%d lines, want 16 (12 header lines, a blank, the columns, 2 rows):\n%s", n, doc)
	}
}

// A row keeps its own subtype when it is also the target's own entity.
func TestCSVSameEntity(t *testing.T) {
	rep := csvRep()
	rep.Connections = []connectionOut{{Entity: "e", EntityType: "Other", Subtype: "Bridge", SameEntity: true, Received: "1.000000", Sent: "0.000000"}}
	_, _, rows := readCSV(t, csvReport(rep))
	if len(rows) != 1 || rows[0][2] != "Bridge; Same entity (not scored)" {
		t.Errorf("rows = %q", rows)
	}
}

// csvShape is how wide a chain's rows are: its addresses, the decimals and the
// digits before the point of its amounts, and the prefix of its transactions.
type csvShape struct {
	name, address, tx      string
	chars, decimals, whole int
	// view is the view whose rows are rendered: "all" gives a row the reason its
	// branch ended and one side, "direct" both sides and no reason; "" fills every
	// cell, which no report does.
	view string
}

// csvSizeConnections is how many named entities the reference document has.
const csvSizeConnections = 79

// render is the document of n unnamed addresses, limit of them listed, and of
// csvSizeConnections connections with both sides, the widest type and subtype and
// a name as long as an unnamed entity has, every flag and a window. The target's own
// entity is one connection (every one when every cell is filled).
func (s csvShape) render(n, limit int) string {
	addr := func(tag string, i int) string {
		id := fmt.Sprintf("%s%d", tag, i)
		return s.address + strings.Repeat("a", s.chars-len(s.address)-len(id)) + id
	}
	amount := func(i int) *big.Int { // distinct, and of s.whole digits
		top := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(s.decimals+s.whole)), nil)
		return top.Sub(top, big.NewInt(int64(i)))
	}
	text := func(v *big.Int, times int) string {
		return formatUnits(new(big.Int).Mul(v, big.NewInt(int64(times))), s.decimals)
	}
	tx := func(i int) []string { return []string{fmt.Sprintf("%s%064x", s.tx, i)} }

	unnamed := map[string]*unnamedOut{}
	for i := 1; i <= n; i++ {
		u := &unnamedOut{Address: addr("", i), recvRaw: amount(i), sentRaw: new(big.Int), ReceivedHops: intPtr(6), EvidencePath: tx(i)}
		if s.view != "direct" {
			u.Cut = slices.MaxFunc(cutReasons, func(a, b string) int { return len(a) - len(b) })
		}
		if s.view != "all" {
			u.sentRaw, u.SentHops = amount(i), intPtr(6)
		}
		unnamed[u.Address] = u
	}
	rep := csvRep()
	contract := addr("c", 0)
	rep.Summary.Address = addr("t", 0)
	rep.Summary.Asset = assetOut{Asset: contract, Symbol: "USDT", Contract: contract, Decimals: s.decimals}
	rep.Summary.Labels.Owner = licenceUnknownType + " (unnamed) " + addr("t", 0)
	rep.Summary.Received, rep.Summary.Sent, rep.Summary.Balance = text(amount(1), n), text(amount(1), n), text(amount(1), n)
	rep.Params.Complete = false
	if s.view != "direct" {
		rep.Params.View, rep.Params.MaxHopsReached = "all", 6
	}
	rep.Params.Window["after_time"] = "2026-09-01T00:00:00Z"
	rep.Params.FlagsStatus = map[string]string{}
	for _, f := range flagOrder {
		rep.Params.FlagsStatus[f.key] = "found"
	}
	rep.Unattributed = map[string]string{"received": text(amount(0), n+1), "sent": text(amount(0), n+1)}
	for i := 1; i <= csvSizeConnections; i++ {
		c := connectionOut{Entity: licenceUnknownType + " (unnamed) " + addr("e", i), EntityType: licenceUnknownType, Subtype: "No-KYC swap", SameEntity: i == 1,
			Received: text(amount(i), 1), Sent: text(amount(i), 1), ReceivedHops: intPtr(6), SentHops: intPtr(6), EvidencePath: tx(i)}
		if s.view == "" {
			c.Subtype, c.SameEntity = "Blocked by issuer", true
		}
		rep.Connections = append(rep.Connections, c)
	}
	rep.UnnamedConnections, rep.UnnamedMore = unnamedRows(unnamed, limit, s.decimals)
	return csvReport(rep)
}

// The document at the default limit against the 150,000 characters a chat client
// takes. Its widest rows by chain, with fifteen digits before the point (eight for
// bitcoin, whose supply has no more), stay a tenth under that on tron and bitcoin
// and 8 % under it on ethereum; a document with every cell filled and ten
// digits, wider than any report, stays under it. More connections, longer labels
// or wider amounts are not bounded, and neither is a limit the caller raises.
func TestCSVSize(t *testing.T) {
	const client = 150_000
	n := 2 * defaultThresholds.CounterpartyLimit // the limit is per direction
	for _, tc := range []struct {
		csvShape
		bound int
	}{
		{csvShape{name: "ethereum, direct", address: "0x", tx: "0x", chars: 42, decimals: 18, whole: 15, view: "direct"}, client * 92 / 100},
		{csvShape{name: "tron, all", address: "T", chars: 34, decimals: 18, whole: 15, view: "all"}, client * 9 / 10},
		{csvShape{name: "bitcoin, direct", address: "bc1p", chars: 62, decimals: 8, whole: 8, view: "direct"}, client * 9 / 10},
		{csvShape{name: "every cell filled", address: "0x", tx: "0x", chars: 42, decimals: 18, whole: 10}, client},
	} {
		for _, limit := range []int{defaultThresholds.UnnamedLimit, csvLimitDefault, 1000, csvLimitMax} {
			doc := tc.render(n, limit)
			t.Logf("%s: %d unnamed addresses, %d listed: %d bytes", tc.name, n, limit, len(doc))
			_, _, rows := readCSV(t, doc)
			listed, more := unnamedAddresses(rows)
			if len(listed) != limit || (more != nil) != (limit < n) {
				t.Errorf("%s, limit %d: %d rows listed and the summed row %q", tc.name, limit, len(listed), more)
			}
			if limit == csvLimitDefault && len(doc) > tc.bound {
				t.Errorf("%s: the document at the default limit of %d is %d bytes, want <= %d", tc.name, limit, len(doc), tc.bound)
			}
		}
	}
}
