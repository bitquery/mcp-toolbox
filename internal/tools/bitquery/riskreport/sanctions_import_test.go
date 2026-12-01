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
	"slices"
	"testing"
)

// The published lists reach the labels under two kinds of source: one per list
// (ofac, uk-ofsi, ...) and one import of all of them, labels-processor:sanctions,
// which since 2026-10-26 holds most of the rows. With the served labelSources both
// are sanctions lists; nothing else under the import's prefix is.
func TestTheSanctionsImportIsASanctionsList(t *testing.T) {
	const imp = "labels-processor:sanctions"
	row := func(value, source string) map[string]any { return labelOf("sanctioned-entity", value, source) }
	subject := func(rows ...map[string]any) (map[string]any, map[string]any) {
		chain := &fakeChain{assets: []map[string]any{usdtAssetRow("1000000000", "0", 1, 0)},
			edges: []map[string]any{edgeRow("in", plainSender, "1000000000", "1000000000", "1000000000", 1, [4]string{"1", "1", "1000000000", "1000000000"}, "aa")}}
		tool := newTestTool(t, chain, &fakeLabels{rows: map[string][]map[string]any{at5Target: rows}})
		out := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target, "view": "direct"}))
		return out["score"].(map[string]any), selfFlag(t, out)["detail"].(map[string]any)
	}
	for _, v := range []struct{ value, typ string }{
		{"sanctioned-by-ofac-lazarus-group", "Sanctions"}, {"sanctioned-by-uk-example-company", "Sanctions"}, {"israeli-seizure-order-aso-1", "Terrorism Financing"},
	} {
		sc, d := subject(row(v.value, imp))
		if sc["value"] != float64(100) || sc["own_listing"] != float64(100) {
			t.Errorf("%s: score %v", v.value, sc)
		}
		if d["entity_type"] != v.typ || d["label_source"] != imp || d["label_source_class"] != "sanctions-list" {
			t.Errorf("%s: detail %v", v.value, d)
		}
	}
	for _, source := range []string{"labels-processor:banned", "labels-processor:arkham", imp + "-expansion", "x-" + imp, "workflow:sanctioned-entity-expansion-v1"} {
		sc, d := subject(row("sanctioned-by-ofac-example-party", source))
		if sc["own_listing"] != nil || sc["value"] != float64(45) || d["label_source_class"] != "vendor" {
			t.Errorf("%s: score %v, detail %v", source, sc, d)
		}
	}

	// A list's own source names the entity, the import is shown beside it, and of
	// two lists in the import one names it whatever the order of the rows.
	contact := func(rows ...map[string]any) map[string]any {
		chain := &fakeChain{assets: []map[string]any{usdtAssetRow("1000000000", "0", 1, 0)},
			edges: []map[string]any{edgeRow("in", plainSender, "1000000000", "1000000000", "1000000000", 1, [4]string{"1", "1", "1000000000", "1000000000"}, "aa")}}
		tool := newTestTool(t, chain, &fakeLabels{rows: map[string][]map[string]any{plainSender: rows}})
		out := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target, "view": "direct"}))
		conns := out["connections"].([]any)
		if len(conns) != 1 {
			t.Fatalf("connections %v", conns)
		}
		return conns[0].(map[string]any)
	}
	for _, c := range []struct {
		rows         []map[string]any
		name, source string
		others       []any
	}{
		{[]map[string]any{row("sanctioned-by-uk-xinbi-company-limited", "uk-ofsi"), row("sanctioned-by-ofac-xinbi-guarantee", imp)}, "xinbi-company-limited", "uk-ofsi", []any{imp}},
		{[]map[string]any{row("sanctioned-by-ofac-xinbi-guarantee", "ofac"), row("sanctioned-by-uk-xinbi-company-limited", imp)}, "xinbi-guarantee", "ofac", []any{imp}},
		{[]map[string]any{row("sanctioned-by-ofac-xinbi-guarantee", imp), row("sanctioned-by-uk-xinbi-company-limited", imp)}, "xinbi-guarantee", imp, nil},
		{[]map[string]any{row("sanctioned-by-ofac-xinbi-guarantee", imp), row("sanctioned-xinbi", "labels-processor:arkham")}, "xinbi-guarantee", imp, []any{"labels-processor:arkham"}},
	} {
		for range 2 {
			slices.Reverse(c.rows)
			got := contact(c.rows...)
			others, _ := got["other_sources"].([]any)
			if got["entity"] != c.name || got["label_source"] != c.source || got["label_source_class"] != "sanctions-list" || !slices.Equal(others, c.others) {
				t.Errorf("connection %v from %v", got, c.rows)
			}
		}
	}
}
