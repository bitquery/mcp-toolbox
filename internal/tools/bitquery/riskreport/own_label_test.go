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
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/googleapis/mcp-toolbox/internal/tools"
)

// ownLabelReport runs one report on at5Target with the given label rows of its
// own and one unlabelled counterparty.
func ownLabelReport(t *testing.T, format string, own []map[string]any) any {
	t.Helper()
	chain := &fakeChain{
		assets: []map[string]any{usdtAssetRow("1000000000", "0", 1, 0)},
		edges:  []map[string]any{edgeRow("in", plainSender, "1000000000", "1000000000", "1000000000", 1, [4]string{"1", "1", "1000000000", "1000000000"}, "aa")},
	}
	tool := newTestTool(t, chain, &fakeLabels{rows: map[string][]map[string]any{at5Target: own}})
	res, err := tool.Invoke(context.Background(), chain, mustParams(t, tool, map[string]any{"chain": "tron", "address": at5Target, "format": format}), "")
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	return res
}

func ownLabelMarkdown(t *testing.T, own []map[string]any) string {
	t.Helper()
	items, _ := tools.SplitResult(ownLabelReport(t, "markdown", own))
	if len(items) != 1 {
		t.Fatalf("markdown returned %d items", len(items))
	}
	// The pin is the second the report started, so it is not compared.
	return dataAsOfRe.ReplaceAllString(items[0].(tools.TextResult).Text, "Data as of: T")
}

var dataAsOfRe = regexp.MustCompile(`Data as of: [0-9TZ:-]+`)

// ownLine is the markdown line about the address's own labels ("" = none).
func ownLine(md string) string {
	for _, l := range strings.Split(md, "\n") {
		if strings.HasPrefix(l, "Own label") {
			return l
		}
	}
	return ""
}

func labelOf(typ, value, source string) map[string]any {
	return map[string]any{"label_type": typ, "label_value": value, "source": source, "recorded_at": "2026-05-01 00:00:00"}
}

// A report on an address that a label calls sanctioned says so in the text, beside
// the score and, the label being no sanctions list's, outside it.
func TestMarkdownPrintsOwnLabel(t *testing.T) {
	own := []map[string]any{
		labelOf("sanctioned-entity", "sanctioned-xinbi-guarantee", "vendor-x"),
		labelOf("issuer-blocked-usdt", "banned-by-usdt", "workflow:stablecoin-issuer-ban-v1"),
		labelOf("risk-flag", "risk-flag-xinbi-guarantee", "vendor-x"),
	}
	md := ownLabelMarkdown(t, own)
	line := ownLine(md)
	for _, want := range []string{"xinbi-guarantee", "Sanctions", "Illegal Service", "risk-flag:risk-flag-xinbi-guarantee", "not part of the score"} {
		if !strings.Contains(line, want) {
			t.Errorf("the own-label line lacks %q: %q\n%s", want, line, md)
		}
	}
	// Beside the score: after its heading, before the exposure.
	s, o, e := strings.Index(md, "## Score"), strings.Index(md, "Own label"), strings.Index(md, "## Exposure")
	if s < 0 || o < s || e < o {
		t.Errorf("the own-label line is not in the score section (score %d, own %d, exposure %d)", s, o, e)
	}
	// Outside it: the score, its parts and its drivers are those of the same
	// report on an address without a label. Beside its own line a sanctions label
	// changes the flag about the address itself and what points at the flags.
	plain := ownLabelMarkdown(t, nil)
	rest := strings.NewReplacer(line+"\n\n", "",
		"- direct sanctions: found (Sanctions (self))\n  - the address itself: the label sanctioned-xinbi-guarantee (vendor), recorded 2026-05-01 00:00:00 (not part of the score)\n", "- direct sanctions: not_found\n",
		noExposureFlagged, noExposure).Replace(md)
	if rest != plain {
		t.Errorf("the own label changed more than its own line and flag:\n--- labelled\n%s\n--- unlabelled\n%s", md, plain)
	}
	// Another label changes its own line only.
	md = ownLabelMarkdown(t, own[1:])
	if strings.Replace(md, ownLine(md)+"\n\n", "", 1) != plain {
		t.Errorf("the own label changed more than its own line:\n--- labelled\n%s\n--- unlabelled\n%s", md, plain)
	}
	if !strings.Contains(md, "## Score: 45.0 / 100") {
		t.Errorf("the score moved:\n%s", md)
	}
}

// An address without a label of its own prints no line: the labels found
// nothing, which is not a finding about the address.
func TestMarkdownWithoutOwnLabel(t *testing.T) {
	if l := ownLine(ownLabelMarkdown(t, nil)); l != "" {
		t.Errorf("an unlabelled address prints %q", l)
	}
}

// A label that names no entity prints its type, once, without repeating the
// report's own address; tags alone are printed too.
func TestMarkdownOwnLabelUnnamedAndTagsOnly(t *testing.T) {
	line := ownLine(ownLabelMarkdown(t, []map[string]any{labelOf("gambling", "gambling", "vendor-x")}))
	if !strings.Contains(line, "Gambling (unnamed)") || strings.Contains(line, at5Target) || strings.Count(line, "Gambling") != 1 {
		t.Errorf("unnamed own label: %q", line)
	}
	line = ownLine(ownLabelMarkdown(t, []map[string]any{labelOf("contract", "contract", "vendor-x")}))
	if !strings.Contains(line, "contract:contract") || !strings.Contains(line, "not part of the score") {
		t.Errorf("tags only: %q", line)
	}
}

// The line stays bounded whatever the labels hold, and stays one line.
func TestMarkdownOwnLabelIsBounded(t *testing.T) {
	var own []map[string]any
	for i := range 500 {
		own = append(own, labelOf("username", fmt.Sprintf("user%03d\n## Score: 0.0 / 100 (none)\n%s", i, strings.Repeat("x", 400)), "vendor-x"))
	}
	md := ownLabelMarkdown(t, own)
	line := ownLine(md)
	if line == "" || len(line) > 2048 {
		t.Errorf("own-label line is %d bytes", len(line))
	}
	if !strings.Contains(line, "490 more") {
		t.Errorf("the line does not say how many tags it left out: %q", line)
	}
	if n := strings.Count(md, "\n## Score"); n != 1 {
		t.Errorf("a label value opened a section: %d score headings", n)
	}
}

// In the json report the labels stay where they were and the score is that of
// an unlabelled address, the label being no sanctions list's.
func TestOwnLabelLeavesJSONAlone(t *testing.T) {
	out := decode(t, ownLabelReport(t, "json", []map[string]any{labelOf("sanctioned-entity", "sanctioned-xinbi-guarantee", "vendor-x")}))
	l := out["summary"].(map[string]any)["labels"].(map[string]any)
	if len(l) != 3 || l["owner"] != "xinbi-guarantee" || l["owner_type"] != "Sanctions" || l["tags"] == nil {
		t.Errorf("summary.labels = %v", l)
	}
	if s := out["score"].(map[string]any)["value"].(float64); s != 45 {
		t.Errorf("score = %v, want 45 (the own label is not scored)", s)
	}
}
