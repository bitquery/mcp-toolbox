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

import (
	"slices"
	"strings"
	"testing"
)

// TestMarkdownSidesBIT16383 covers the "Total flow" segment per side. A side the
// call did not ask for (direction=in or out) printed a bare "$" ("out $"), which
// reads as a lost number; a requested side with no transfer printed the same bare
// "$". Each side now says what it is: not requested, none, unpriced, or its sum.
func TestMarkdownSidesBIT16383(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	render := func(dir string, tot totalsOut) string {
		r := result{
			Chain:     "ethereum",
			Window:    windowOut{AfterTime: "2026-11-09 00:00:00", BeforeTime: "2026-11-11 00:00:00"},
			Totals:    tot,
			direction: dir,
		}
		return r.markdown()
	}
	cases := []struct {
		name string
		dir  string
		tot  totalsOut
		want string
	}{
		{"direction=in leaves out unrequested", "in",
			totalsOut{UsdIn: f(1000), UsdTotal: 1000, TransfersIn: 2},
			"Total flow $1000.00 (in $1000.00, out not requested); "},
		{"direction=out leaves in unrequested", "out",
			totalsOut{UsdOut: f(234.56), UsdTotal: 234.56, TransfersOut: 1},
			"Total flow $234.56 (in not requested, out $234.56); "},
		{"both, one side without transfers", "both",
			totalsOut{UsdOut: f(234.56), UsdTotal: 234.56, TransfersOut: 1},
			"Total flow $234.56 (in none, out $234.56); "},
		{"both, one side unpriced", "both",
			totalsOut{UsdOut: f(10), UsdTotal: 10, TransfersIn: 3, TransfersOut: 1, NoPrice: 3},
			"Total flow $10.00 (in unpriced, out $10.00); "},
		{"empty window", "both",
			totalsOut{},
			"Total flow $0.00 (in none, out none); "},
		{"direction unset reads as both", "",
			totalsOut{UsdIn: f(1), UsdOut: f(2), UsdTotal: 3, TransfersIn: 1, TransfersOut: 1},
			"Total flow $3.00 (in $1.00, out $2.00); "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			md := render(c.dir, c.tot)
			if !strings.Contains(md, c.want) {
				t.Errorf("want %q in:\n%s", c.want, md)
			}
			for _, bad := range []string{"in $,", "out $)", "in $ ", "out $;"} {
				if strings.Contains(md, bad) {
					t.Errorf("bare dollar %q in:\n%s", bad, md)
				}
			}
		})
	}
}

// TestMarkdownPickRuleOnlyWithLabelBIT16383: the label-pick legend (about 1,700
// characters) explains how a counterparty's label was chosen; it was appended to
// every answer, including one whose counterparties carry no label at all. The JSON
// answer keeps pick_rule on every call; the markdown shows it only when a returned
// row was labeled.
func TestMarkdownPickRuleOnlyWithLabelBIT16383(t *testing.T) {
	const rule = "Label_Type pick: test legend"
	r := result{
		Chain:    "ethereum",
		PickRule: rule,
		Counterparties: []cpRow{
			{Counterparty: "0x01", LabelStatus: statusNone},
			{Counterparty: "0x02", LabelStatus: statusNoCoverage},
		},
	}
	if md := r.markdown(); strings.Contains(md, rule) {
		t.Errorf("legend shown with no labeled counterparty:\n%s", md)
	}
	for _, st := range []labelStatus{statusLabeled, statusUnlabeled} {
		r2 := r
		r2.Counterparties = append(slices.Clone(r.Counterparties), cpRow{Counterparty: "0x03", LabelStatus: st})
		if md := r2.markdown(); !strings.Contains(md, rule) {
			t.Errorf("legend missing with a %s counterparty:\n%s", st, md)
		}
	}
}

// TestMarkdownBudgetStopBIT16383: the budget-stop answer totals nothing, so it must
// not read as a measured empty flow ("in none, out none" or "$0.00").
func TestMarkdownBudgetStopBIT16383(t *testing.T) {
	r := result{Chain: "ethereum", Partial: true, summaryOnly: true, direction: "both"}
	md := r.markdown()
	if !strings.Contains(md, "Total flow: not measured; ") || strings.Contains(md, "none") {
		t.Errorf("budget stop rendered as a measured flow:\n%s", md)
	}
	tr := typeResult{Chain: "ethereum", Partial: true, summaryOnly: true}
	if md := tr.markdown(); !strings.Contains(md, "Share base (total flow in + out): not measured.") {
		t.Errorf("label_type budget stop rendered as a measured flow:\n%s", md)
	}
}

// TestTypeMarkdownSidesBIT16383: group_by=label_type printed "out $0.00" for a side
// direction=in never read, a zero that was not measured.
func TestTypeMarkdownSidesBIT16383(t *testing.T) {
	r := typeResult{Chain: "ethereum", ShareBaseUsd: 50, ShareBaseUsdIn: 50, direction: "in"}
	md := r.markdown()
	if want := "Share base (total flow in + out): $50.00 (in $50.00, out not requested)."; !strings.Contains(md, want) {
		t.Errorf("want %q in:\n%s", want, md)
	}
	r = typeResult{Chain: "ethereum", ShareBaseUsd: 50, ShareBaseUsdIn: 20, ShareBaseUsdOut: 30}
	if want := "(in $20.00, out $30.00)."; !strings.Contains(r.markdown(), want) {
		t.Errorf("both sides changed: want %q in:\n%s", want, r.markdown())
	}
}
