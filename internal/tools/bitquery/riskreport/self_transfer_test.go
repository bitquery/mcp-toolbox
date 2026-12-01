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

// A report of 2026-12-01 on a sanctioned Ethereum address named the address
// itself as a risky counterparty in another asset, because it had sent itself a
// token. A transfer to itself is no contact: it raises no flag, sets no floor and
// is left out of the score, in the report asset and outside it.
func TestTheAddressIsNotItsOwnCounterparty(t *testing.T) {
	const other = "TB8hKVScKC9w8QnDnNKJyDwjAPf37rJQfB"
	in, out := [4]string{"3", "3", "1000000000", "1000000000"}, [4]string{"2", "2", "1000000000", "1000000000"}
	tron := func(contact string) *fakeChain {
		return &fakeChain{
			assets: []map[string]any{usdtAssetRow("1000000000", "1000000000", 3, 2)},
			edges: []map[string]any{
				edgeRow("in", plainSender, "600000000", "600000000", "600000000", 1, in, "aa"),
				edgeRow("in", at5Target, "400000000", "400000000", "400000000", 1, in, "bb"),
				edgeRow("out", plainSender, "600000000", "600000000", "600000000", 1, out, "cc"),
				edgeRow("out", at5Target, "400000000", "400000000", "400000000", 1, out, "bb"),
			},
			other: []map[string]any{
				edgeRow("in", contact, "500", "500", "500", 9, [4]string{"1", "9", "500", "500"}, "dd"),
				edgeRow("out", contact, "500", "500", "500", 9, [4]string{"1", "9", "500", "500"}, "dd"),
			},
		}
	}
	ofac := func() map[string]any { return labelOf("sanctioned-entity", "sanctioned-by-ofac-example-party", "ofac") }
	counterparties := func(out map[string]any, typ string) []string {
		var cs []string
		for _, f := range flagsOf(out, typ) {
			c, _ := f["detail"].(map[string]any)["counterparty"].(string)
			cs = append(cs, c)
		}
		return cs
	}
	report := func(chain *fakeChain, rows map[string][]map[string]any, view string) (map[string]any, map[string]any) {
		tool := newTestTool(t, chain, &fakeLabels{rows: rows})
		o := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target, "view": view}))
		return o, o["score"].(map[string]any)
	}

	for _, view := range []string{"direct", "all"} {
		o, _ := report(tron(at5Target), map[string][]map[string]any{at5Target: {ofac()}}, view)
		// Its own label is the one finding: no counterparty in it.
		if got := counterparties(o, "direct_sanctions"); !slices.Equal(got, []string{""}) {
			t.Errorf("%s: direct_sanctions names %q", view, got)
		}
		if got := counterparties(o, "other_asset_direct_risk"); got != nil {
			t.Errorf("%s: other_asset_direct_risk names %q", view, got)
		}
		status := o["at_a_glance"].(map[string]any)["flags_status"].(map[string]any)
		if status["direct_sanctions"] != "found" || status["other_asset_direct_risk"] != "not_found" {
			t.Errorf("%s: flags_status %v", view, status)
		}

		// Another address under the same label stays a finding in both.
		o, _ = report(tron(other), map[string][]map[string]any{at5Target: {ofac()}, other: {ofac()}, plainSender: {ofac()}}, view)
		if got := counterparties(o, "direct_sanctions"); !slices.Equal(got, []string{"", plainSender, plainSender}) {
			t.Errorf("%s: direct_sanctions names %q", view, got)
		}
		if got := counterparties(o, "other_asset_direct_risk"); !slices.Equal(got, []string{other, other}) {
			t.Errorf("%s: other_asset_direct_risk names %q", view, got)
		}
	}

	// Two types, each the heavier in one direction: what it sent itself is not
	// the owner's type, and is still its own.
	own := map[string][]map[string]any{at5Target: {labelOf("scam", "example-scam", "vendor-x"), labelOf("gambling", "example-casino", "vendor-x")}}
	o, sc := report(tron(plainSender), own, "direct")
	if ot := o["summary"].(map[string]any)["labels"].(map[string]any)["owner_type"]; ot != "Scam" {
		t.Fatalf("the fixture's owner type is %v", ot)
	}
	if sc["direct_floor"] != float64(0) || sc["direct_floor_from"] != nil {
		t.Errorf("the address sets its own floor: %v from %v", sc["direct_floor"], sc["direct_floor_from"])
	}
	if sc["sent_score"] != float64(45) || sc["received_score"] != float64(45) || sc["value"] != float64(45) {
		t.Errorf("what it sent itself is scored: %v", sc)
	}
	for _, c := range o["connections"].([]any) {
		if cm := c.(map[string]any); cm["same_entity"] != true {
			t.Errorf("a connection of its own that is not same_entity: %v", cm)
		}
	}

	// Another address of the name and type that only a direction gives it: what it
	// sent that address is scored, what it sent itself is not, whichever row comes
	// first, and every form of the report tells them apart.
	for _, selfFirst := range []bool{false, true} {
		chain := tron(plainSender)
		if selfFirst {
			chain.edges[2], chain.edges[3] = chain.edges[3], chain.edges[2]
		}
		rows := map[string][]map[string]any{at5Target: own[at5Target], plainSender: {labelOf("gambling", "example-casino", "vendor-x")}}
		run := func(format string) any {
			tool := newTestTool(t, chain, &fakeLabels{rows: rows})
			return invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target, "view": "direct", "direction": "sent", "format": format})
		}
		o := decode(t, run("json"))
		if sc := o["score"].(map[string]any); sc["sent_score"] != float64(75) || sc["direct_floor_from"].(map[string]any)["counterparty"] != plainSender {
			t.Errorf("self first %v: score %v", selfFirst, sc)
		}
		var got []string
		for _, c := range o["connections"].([]any) {
			cm := c.(map[string]any)
			got = append(got, fmt.Sprintf("%v %v %v", cm["entity"], cm["sent"], cm["same_entity"] == true))
		}
		if want := []string{"example-casino 600.000000 false", "example-casino 400.000000 true"}; !slices.Equal(got, want) {
			t.Errorf("self first %v: connections %q, want %q", selfFirst, got, want)
		}
		doc := run("csv").(tools.TextResult).Text
		for _, want := range []string{"example-casino,Gambling,,0.000000,,600.000000,1,cc\n", "example-casino,Gambling,Same entity (not scored),0.000000,,400.000000,1,bb\n"} {
			if !strings.Contains(doc, want) {
				t.Errorf("self first %v: csv\n%s\nwant %s", selfFirst, doc, want)
			}
		}
	}

	// At or below dust.
	dust := tron(plainSender)
	dust.edges = []map[string]any{
		edgeRow("in", plainSender, "999999000", "999999000", "999999000", 2, in, "aa"),
		edgeRow("in", at5Target, "1000", "0", "1000", 1, in, "bb"),
		edgeRow("out", plainSender, "999999000", "999999000", "999999000", 1, out, "cc"),
		edgeRow("out", at5Target, "1000", "0", "1000", 1, out, "bb"),
	}
	o, _ = report(dust, map[string][]map[string]any{at5Target: {ofac()}}, "direct")
	if got := counterparties(o, "risky_dust"); got != nil {
		t.Errorf("risky_dust names %q", got)
	}

	// Ethereum, the address as a checksum spells it.
	const typed = "0xAbCdEf0123456789aBcDeF0123456789AbCdEf01"
	lower := strings.ToLower(typed)
	totals := [4]string{"1", "1", "6000000000000000000", "6000000000000000000"}
	eth := &fakeEthChain{price: "2500", assets: []map[string]any{ethNativeAssetRow("6000000000000000000", "0", 1, 0)},
		edges: []map[string]any{edgeRow("in", ethPlain, "6000000000000000000", "6000000000000000000", "6000000000000000000", 1, totals, "aa")},
		other: []map[string]any{edgeRow("in", lower, "500", "500", "500", 2, totals, "bb"), edgeRow("out", lower, "500", "500", "500", 2, totals, "bb")}}
	et := newEthTestToolWith(t, eth, &fakeLabels{rows: map[string][]map[string]any{lower: {ofac()}}}, nil)
	o = decode(t, invokeReport(t, et, eth, map[string]any{"chain": "ethereum", "address": typed, "asset": "ETH"}))
	if got := counterparties(o, "other_asset_direct_risk"); got != nil {
		t.Errorf("ethereum: other_asset_direct_risk names %q", got)
	}
	if got := counterparties(o, "direct_sanctions"); !slices.Equal(got, []string{""}) {
		t.Errorf("ethereum: direct_sanctions names %q", got)
	}
}
