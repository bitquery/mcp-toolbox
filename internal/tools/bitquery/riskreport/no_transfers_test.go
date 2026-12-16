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
	"strings"
	"testing"

	"github.com/googleapis/mcp-toolbox/internal/tools"
)

// noTransfersInvoke runs a Tron report on at5Target whose window holds no transfer
// of the report asset: assets is what the assets statement returns, own the
// address's own label rows.
func noTransfersInvoke(t *testing.T, assets, own []map[string]any, extra map[string]any) (any, *fakeChain) {
	t.Helper()
	chain := &fakeChain{assets: assets}
	tool := newTestTool(t, chain, &fakeLabels{rows: map[string][]map[string]any{at5Target: own}})
	p := map[string]any{"chain": "tron", "address": at5Target}
	for k, v := range extra {
		p[k] = v
	}
	res, err := tool.Invoke(context.Background(), chain, mustParams(t, tool, p), "")
	if err != nil {
		t.Fatalf("Invoke: %v (BIT-16383: an address with no transfers in the window is a report, not an error)", err)
	}
	return res, chain
}

func notesOf(out map[string]any) []string {
	var notes []string
	for _, n := range out["params"].(map[string]any)["notes"].([]any) {
		notes = append(notes, n.(string))
	}
	return notes
}

func noteWith(notes []string, sub string) string {
	for _, n := range notes {
		if strings.Contains(n, sub) {
			return n
		}
	}
	return ""
}

// TestNoTransfersIsAReportBIT16383: no transfer in the window was an error; it is a
// report that says so, scores nothing, reads no counterparty and names the last
// transfer on record so the caller knows how far to widen the window.
func TestNoTransfersIsAReportBIT16383(t *testing.T) {
	quiet := usdtAssetRow("0", "0", 0, 0) // transfers outside the window only
	for _, c := range []struct {
		name     string
		assets   []map[string]any
		lastSeen string // "" = the note names no date
	}{
		{"nothing on record", nil, ""},
		{"activity outside the window", []map[string]any{quiet}, "2026-09-08 08:00:03"},
	} {
		t.Run(c.name, func(t *testing.T) {
			res, chain := noTransfersInvoke(t, c.assets, nil, nil)
			out := decode(t, res)
			p := out["params"].(map[string]any)
			if p["no_transfers_in_window"] != true || p["complete"] != false {
				t.Errorf("no_transfers_in_window = %v, complete = %v", p["no_transfers_in_window"], p["complete"])
			}
			if sc := out["score"].(map[string]any); sc["value"] != float64(0) || sc["own_listing"] != nil {
				t.Errorf("score %v", sc)
			}
			fs := p["flags_status"].(map[string]any)
			for _, typ := range []string{"poisoning", "pass_through", "risky_dust", "other_asset_direct_risk", "frozen"} {
				if fs[typ] != "not_evaluated" {
					t.Errorf("flags_status[%s] = %v, want not_evaluated: nothing was there to evaluate", typ, fs[typ])
				}
			}
			if fs["direct_sanctions"] != "not_found" {
				t.Errorf("flags_status[direct_sanctions] = %v", fs["direct_sanctions"])
			}
			n := noteWith(notesOf(out), "no transfers")
			if n == "" || !strings.Contains(n, "after_time") {
				t.Errorf("notes %q: want one saying there were no transfers and how to widen the window", notesOf(out))
			}
			if c.lastSeen != "" && !strings.Contains(n, c.lastSeen) {
				t.Errorf("note %q does not name the last transfer on record %s", n, c.lastSeen)
			}
			if len(chain.statements) != 1 {
				t.Errorf("chain statements = %d, want only the assets read", len(chain.statements))
			}
			if out["at_a_glance"].(map[string]any)["score"] != float64(0) {
				t.Errorf("at_a_glance %v", out["at_a_glance"])
			}
		})
	}
}

// TestNoTransfersListedAddressBIT16383: an address a sanctions list names must not
// read clean because its window was empty: its own listing is still read and scored.
func TestNoTransfersListedAddressBIT16383(t *testing.T) {
	res, _ := noTransfersInvoke(t, nil, []map[string]any{ofacRow()}, nil)
	out := decode(t, res)
	if f := selfFlag(t, out); f == nil {
		return
	}
	sc := out["score"].(map[string]any)
	if sc["own_listing"] != float64(100) || sc["value"] != float64(100) {
		t.Errorf("score %v, want own_listing 100", sc)
	}
	if fs := out["params"].(map[string]any)["flags_status"].(map[string]any); fs["direct_sanctions"] != "found" {
		t.Errorf("flags_status[direct_sanctions] = %v", fs["direct_sanctions"])
	}
	// The label names the owner, as on a report with transfers.
	if l := out["summary"].(map[string]any)["labels"].(map[string]any); l["owner"] == nil || l["owner"] == "" || l["owner_type"] != "Sanctions" {
		t.Errorf("labels %v", l)
	}
}

// TestNoTransfersAssetNamedBIT16383: an asset the caller asked for is named in the
// note, which also says that leaving asset empty reads every asset.
func TestNoTransfersAssetNamedBIT16383(t *testing.T) {
	res, _ := noTransfersInvoke(t, nil, nil, map[string]any{"asset": "TRX"})
	out := decode(t, res)
	n := noteWith(notesOf(out), "no transfers")
	if !strings.Contains(n, "TRX") || !strings.Contains(n, "asset empty") {
		t.Errorf("note %q", n)
	}
}

// TestNoTransfersMarkdownBIT16383: the document says what happened, with no empty
// asset line ("Asset : received , sent") and no claim about scored flow.
func TestNoTransfersMarkdownBIT16383(t *testing.T) {
	res, _ := noTransfersInvoke(t, nil, nil, map[string]any{"format": "markdown"})
	items, _ := tools.SplitResult(res)
	md := items[0].(tools.TextResult).Text
	for _, want := range []string{"## Score: 0.0 / 100", "complete: false", "\nNo transfers in the window, so no flow was assessed.\n"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	for _, bad := range []string{"Asset : received", "the scored flow carries no risk weight"} {
		if strings.Contains(md, bad) {
			t.Errorf("markdown has %q:\n%s", bad, md)
		}
	}
	res, _ = noTransfersInvoke(t, nil, nil, map[string]any{"format": "csv"})
	items, _ = tools.SplitResult(res)
	csv := items[0].(tools.TextResult).Text
	for _, want := range []string{at5Target, "Status,\"partial; view direct; no transfers in the window, so no flow was assessed\"\n",
		"\"Received, any asset\",0\n", "Asset,any asset\n"} {
		if !strings.Contains(csv, want) {
			t.Errorf("csv lacks %q:\n%s", want, csv)
		}
	}
}

// TestNoTransfersViewAllBIT16383: the default view (all, on Tron) walks no hop, and
// the JSON keeps its lists as lists.
func TestNoTransfersViewAllBIT16383(t *testing.T) {
	res, _ := noTransfersInvoke(t, nil, nil, map[string]any{"view": "all"})
	out := decode(t, res)
	p := out["params"].(map[string]any)
	if p["view"] != "all" || p["max_hops_reached"] != float64(0) || p["complete"] != false {
		t.Errorf("params view %v, max_hops_reached %v, complete %v", p["view"], p["max_hops_reached"], p["complete"])
	}
	if a, ok := out["summary"].(map[string]any)["assets"].([]any); !ok || len(a) != 0 {
		t.Errorf("summary.assets = %v, want []", out["summary"].(map[string]any)["assets"])
	}
	if noteWith(notesOf(out), "no transfers") == "" {
		t.Errorf("notes %q", notesOf(out))
	}
}
