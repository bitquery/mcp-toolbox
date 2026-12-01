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
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/googleapis/mcp-toolbox/internal/tools"
)

// A staging report of 2026-12-01 on an address that OFAC and Japan list named the
// Japanese label and printed the other nowhere. Every label of a published list is
// in list_labels, beside the one that names the entity.
func TestEveryListLabelIsShown(t *testing.T) {
	const imp, second = "labels-processor:sanctions", "TB8hKVScKC9w8QnDnNKJyDwjAPf37rJQfB"
	row := func(value, source string) map[string]any { return labelOf("sanctioned-entity", value, source) }
	ofacRow := func() map[string]any { return row("sanctioned-by-ofac-lazarus-group", imp) }
	japanRow := func() map[string]any {
		r := row("sanctioned-by-japan-lazarus-group", imp)
		r["recorded_at"] = "2026-06-02 00:00:00"
		return r
	}
	vendorRows := func() []map[string]any {
		return []map[string]any{row("sanctioned-north-korea-lazarus-group", "labels-processor:arkham"), row("sanctioned-lazarus-group", "labels-query-service:metasleuth")}
	}
	text := func(v any) []string {
		var out []string
		ls, _ := v.([]any)
		for _, l := range ls {
			m := l.(map[string]any)
			out = append(out, fmt.Sprintf("%v|%v|%v", m["label_value"], m["label_source"], m["label_recorded_at"]))
		}
		return out
	}
	japan, ofac := "sanctioned-by-japan-lazarus-group|"+imp+"|2026-06-02 00:00:00", "sanctioned-by-ofac-lazarus-group|"+imp+"|2026-05-01 00:00:00"
	run := func(rows map[string][]map[string]any, format string) any {
		chain := &fakeChain{assets: []map[string]any{usdtAssetRow("1000000000", "0", 2, 0)}, edges: []map[string]any{
			edgeRow("in", plainSender, "600000000", "600000000", "600000000", 1, [4]string{"2", "2", "1000000000", "1000000000"}, "aa"),
			edgeRow("in", second, "400000000", "400000000", "400000000", 1, [4]string{"2", "2", "1000000000", "1000000000"}, "bb")}}
		tool := newTestTool(t, chain, &fakeLabels{rows: rows})
		return invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target, "view": "direct", "format": format})
	}
	md := func(rows map[string][]map[string]any) string {
		return run(rows, "markdown").(tools.TextResult).Text
	}

	// On the reported address, in any order of its rows.
	for _, rows := range [][]map[string]any{append(vendorRows(), ofacRow(), japanRow()), append([]map[string]any{japanRow(), ofacRow(), ofacRow()}, vendorRows()...)} {
		own := map[string][]map[string]any{at5Target: rows}
		d := selfFlag(t, decode(t, run(own, "json")))["detail"].(map[string]any)
		if got := text(d["list_labels"]); !slices.Equal(got, []string{japan, ofac}) {
			t.Errorf("list_labels %q", got)
		}
		// What named the flag before still does.
		if d["label_value"] != "sanctioned-by-japan-lazarus-group" || d["label_source"] != imp || d["entity"] != "lazarus-group" {
			t.Errorf("detail %v", d)
		}
		doc := md(own)
		for _, want := range []string{
			"The address itself carries labels of sanctions lists (own_listing 100.00 in the score): sanctioned-by-japan-lazarus-group, recorded 2026-06-02 00:00:00; sanctioned-by-ofac-lazarus-group, recorded 2026-05-01 00:00:00.\n",
			"  - the address itself: the labels sanctioned-by-japan-lazarus-group (sanctions-list), recorded 2026-06-02 00:00:00; sanctioned-by-ofac-lazarus-group (sanctions-list), recorded 2026-05-01 00:00:00 (own_listing in the score)\n",
		} {
			if !strings.Contains(doc, want) {
				t.Errorf("markdown:\n%s\nwant\n%s", doc, want)
			}
		}
	}

	// One label reads as it did, and a label that is no list's is not in the field.
	d := selfFlag(t, decode(t, run(map[string][]map[string]any{at5Target: append(vendorRows(), ofacRow())}, "json")))["detail"].(map[string]any)
	if got := text(d["list_labels"]); !slices.Equal(got, []string{ofac}) {
		t.Errorf("list_labels %q", got)
	}
	if doc, want := md(map[string][]map[string]any{at5Target: {ofacRow()}}), "The address itself carries a label of a sanctions list (own_listing 100.00 in the score): sanctioned-by-ofac-lazarus-group, recorded 2026-05-01 00:00:00.\n"; !strings.Contains(doc, want) {
		t.Errorf("markdown:\n%s\nwant\n%s", doc, want)
	}
	d = selfFlag(t, decode(t, run(map[string][]map[string]any{at5Target: vendorRows()}, "json")))["detail"].(map[string]any)
	if v, ok := d["list_labels"]; ok {
		t.Errorf("list_labels of vendor labels: %v", v)
	}
	// Both direct sanctions types: the order and the seizure are two listings.
	d = selfFlag(t, decode(t, run(map[string][]map[string]any{at5Target: {ofacRow(), row("israeli-seizure-order-aso-1", "israel-nbctf")}}, "json")))["detail"].(map[string]any)
	if got := text(d["list_labels"]); !slices.Equal(got, []string{"israeli-seizure-order-aso-1|israel-nbctf|2026-05-01 00:00:00", ofac}) {
		t.Errorf("list_labels %q", got)
	}

	// The same value by two routes is one listing, named by the list's own source.
	d = selfFlag(t, decode(t, run(map[string][]map[string]any{at5Target: {ofacRow(), row("sanctioned-by-ofac-lazarus-group", "ofac"), japanRow()}}, "json")))["detail"].(map[string]any)
	if got := text(d["list_labels"]); !slices.Equal(got, []string{"sanctioned-by-ofac-lazarus-group|ofac|2026-05-01 00:00:00", japan}) {
		t.Errorf("list_labels %q", got)
	}
	// A list's row of a type that is no direct sanctions type is not a listing.
	d = selfFlag(t, decode(t, run(map[string][]map[string]any{at5Target: {ofacRow(), labelOf("mixer", "example-mixer", "ofac")}}, "json")))["detail"].(map[string]any)
	if got := text(d["list_labels"]); !slices.Equal(got, []string{ofac}) {
		t.Errorf("list_labels %q", got)
	}

	// On counterparties: the flag has the address's own, the connection those of
	// all its addresses, each once.
	o := decode(t, run(map[string][]map[string]any{
		plainSender: append(vendorRows(), ofacRow()), second: {japanRow(), ofacRow()},
	}, "json"))
	fs := flagsOf(o, "direct_sanctions")
	if len(fs) != 2 {
		t.Fatalf("flags %v", fs)
	}
	for _, f := range fs {
		d := f["detail"].(map[string]any)
		want := []string{ofac}
		if d["counterparty"] == second {
			want = []string{japan, ofac}
		}
		if got := text(d["list_labels"]); !slices.Equal(got, want) {
			t.Errorf("%v: list_labels %q", d["counterparty"], got)
		}
	}
	conns := o["connections"].([]any)
	if len(conns) != 1 {
		t.Fatalf("connections %v", conns)
	}
	c := conns[0].(map[string]any)
	if got := text(c["list_labels"]); !slices.Equal(got, []string{japan, ofac}) {
		t.Errorf("connection list_labels %q", got)
	}
	if c["label_value"] != "sanctioned-by-ofac-lazarus-group" || !slices.Equal(c["other_sources"].([]any), []any{"labels-processor:arkham", "labels-query-service:metasleuth"}) {
		t.Errorf("connection %v", c)
	}

	// Two types on one counterparty: the flag has both listings, the connection, which
	// is of one type, that type's.
	seizure := "israeli-seizure-order-aso-1|israel-nbctf|2026-05-01 00:00:00"
	o = decode(t, run(map[string][]map[string]any{plainSender: {ofacRow(), row("israeli-seizure-order-aso-1", "israel-nbctf")}}, "json"))
	if fs := flagsOf(o, "direct_sanctions"); len(fs) != 1 || !slices.Equal(text(fs[0]["detail"].(map[string]any)["list_labels"]), []string{seizure, ofac}) {
		t.Errorf("flags %v", fs)
	}
	if conns := o["connections"].([]any); len(conns) != 1 || conns[0].(map[string]any)["entity_type"] != "Terrorism Financing" || !slices.Equal(text(conns[0].(map[string]any)["list_labels"]), []string{seizure}) {
		t.Errorf("connections %v", conns)
	}

	// A connection of no list.
	o = decode(t, run(map[string][]map[string]any{plainSender: {labelOf("gambling", "example-casino", "vendor-x")}, second: vendorRows()}, "json"))
	for _, c := range o["connections"].([]any) {
		if v, ok := c.(map[string]any)["list_labels"]; ok {
			t.Errorf("list_labels %v", v)
		}
	}
}
