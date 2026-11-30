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
	"strings"
	"testing"
)

// The exchange guard: an outside provider's money-laundering label on an
// address that also carries an exchange label is evidence, not an entity type.
// The sources are real source names. Most label rows below are shapes read from
// the label directory on 2026-11-30; a Kraken deposit read that day had its
// exchange row from the deposit-sweep heuristic, and the cases that give it a
// curated one are made up.

const (
	srcOnDemand  = "labels-query-service:metasleuth"
	srcBatch     = "labels-processor:metasleuth"
	srcVerified  = "verified-metasleuth"
	srcSweep     = "workflow:tron-cex-deposit-sweep-heuristic-v1"
	srcIssuerBan = "workflow:stablecoin-issuer-ban-v1"
)

func withExchangeGuard(mc *MethodConfig) {
	mc.ExchangeGuard = &ExchangeGuardConfig{
		HolderTypes:   []string{licenceUnknownType},
		HolderClasses: []string{"curated", "vendor"},
		LabelTypes:    []string{"money-laundering"},
		Sources:       []string{`^labels-(query-service|processor):metasleuth$`},
	}
}

func guardMethod(t *testing.T, guard bool) *method {
	t.Helper()
	mc := loadMethodConfig(t)
	if guard {
		withExchangeGuard(&mc)
	}
	m, err := compileMethod(mc)
	if err != nil {
		t.Fatalf("compileMethod: %v", err)
	}
	return m
}

func typesOf(a addressLabels) []string {
	out := []string{}
	for _, l := range a.Types {
		out = append(out, l.Type)
	}
	return out
}

func TestExchangeGuardClassify(t *testing.T) {
	row := func(lt, v, src string) labelRow { return labelRow{LabelType: lt, Value: v, Source: src} }
	cases := []struct {
		name string
		rows []labelRow
		off  string // entity types without the guard
		on   string // entity types with it
	}{
		{"exchange hot wallet, the provider's bare value",
			[]labelRow{row("cex-hot-wallet", "okx-hot-8", srcVerified), row("cex-hot-wallet", "okx-hot", srcOnDemand),
				row("money-laundering", "money-laundering", srcOnDemand)},
			"[Exchange (licence unknown) Exchange (licence unknown) Illegal Service]",
			"[Exchange (licence unknown) Exchange (licence unknown)]"},
		{"exchange hot wallet, a named value no list knows yet",
			[]labelRow{row("cex-hot-wallet", "okx-hot-8", srcVerified), row("money-laundering", "money-laundering-some-new-exchange", srcOnDemand)},
			"[Exchange (licence unknown) Illegal Service]", "[Exchange (licence unknown)]"},
		{"the same label from a source the block does not name keeps its type",
			[]labelRow{row("cex-hot-wallet", "okx-hot-8", srcVerified), row("money-laundering", "money-laundering", "labels-processor:sanctions")},
			"[Exchange (licence unknown) Illegal Service]", "[Exchange (licence unknown) Illegal Service]"},
		{"deposit address, exchange row and risk row from the same on-demand source",
			[]labelRow{row("cex-deposit-address", "okx-deposit", srcOnDemand), row("money-laundering", "money-laundering", srcOnDemand)},
			"[Exchange (licence unknown) Illegal Service]", "[Exchange (licence unknown)]"},
		{"batch rows of the provider are guarded too",
			[]labelRow{row("cex-deposit-address", "kraken-deposit", srcVerified), row("money-laundering", "money-laundering", srcBatch)},
			"[Exchange (licence unknown) Illegal Service]", "[Exchange (licence unknown)]"},
		{"an exchange label of a heuristic alone does not hide the provider's label",
			[]labelRow{row("cex-deposit-address", "kraken-deposit", srcSweep), row("money-laundering", "money-laundering", srcOnDemand)},
			"[Exchange (licence unknown) Illegal Service]", "[Exchange (licence unknown) Illegal Service]"},
		{"an exchange label of the community alone does not hide it either",
			[]labelRow{row("cex-deposit-address", "kraken-deposit", "bitcoinabuse"), row("money-laundering", "money-laundering", srcOnDemand)},
			"[Exchange (licence unknown) Illegal Service]", "[Exchange (licence unknown) Illegal Service]"},
		{"an exchange labelled as laundering by our own workflow keeps its type",
			[]labelRow{row("cex-hot-wallet", "huione-group-hot", srcSweep), row("money-laundering", "huione-group-hot", srcSweep)},
			"[Exchange (licence unknown) Illegal Service]", "[Exchange (licence unknown) Illegal Service]"},
		{"an issuer freeze beside the guarded row still types the address",
			[]labelRow{row("cex-deposit-address", "kraken-deposit", srcVerified), row("issuer-blocked-usdt", "banned-by-usdt", srcIssuerBan),
				row("issuer-blocked-usdt", "banned-by-usdt", "labels-processor:banned"), row("money-laundering", "money-laundering", srcOnDemand)},
			"[Exchange (licence unknown) Illegal Service Illegal Service Illegal Service]",
			"[Exchange (licence unknown) Illegal Service Illegal Service]"},
		{"no exchange label: the provider's label keeps its type",
			[]labelRow{row("money-laundering", "money-laundering", srcOnDemand)},
			"[Illegal Service]", "[Illegal Service]"},
		{"a sanctions label of the provider on an exchange wallet is never guarded",
			[]labelRow{row("cex-hot-wallet", "garantex-hot", srcSweep), row("sanctioned-entity", "sanctioned-garantex", srcOnDemand)},
			"[Exchange (licence unknown) Sanctions]", "[Exchange (licence unknown) Sanctions]"},
		{"a seizure order under a guarded label type is never guarded",
			[]labelRow{row("cex-hot-wallet", "okx-hot", srcOnDemand), row("money-laundering", "terrorist-seizure-order-1", srcOnDemand)},
			"[Exchange (licence unknown) Terrorism Financing]", "[Exchange (licence unknown) Terrorism Financing]"},
		{"a mixer label of the provider on an exchange wallet is not in the guard",
			[]labelRow{row("cex-hot-wallet", "okx-hot", srcOnDemand), row("mixer", "coinjoin", srcOnDemand)},
			"[Exchange (licence unknown) Mixing Service]", "[Exchange (licence unknown) Mixing Service]"},
	}
	off, on := guardMethod(t, false), guardMethod(t, true)
	for _, c := range cases {
		if got := fmt.Sprint(typesOf(off.classify("tron", c.rows))); got != c.off {
			t.Errorf("%s: without the guard %s, want %s", c.name, got, c.off)
		}
		a := on.classify("tron", c.rows)
		if got := fmt.Sprint(typesOf(a)); got != c.on {
			t.Errorf("%s: with the guard %s, want %s", c.name, got, c.on)
		}
		// A guarded row is kept as evidence, never dropped.
		if n := len(a.Types) + len(a.Evidence) + len(a.Attributes); n != len(c.rows) {
			t.Errorf("%s: %d of %d rows kept", c.name, n, len(c.rows))
		}
	}
}

func TestExchangeGuardConfigRefused(t *testing.T) {
	for name, change := range map[string]func(*ExchangeGuardConfig){
		"no sources":            func(g *ExchangeGuardConfig) { g.Sources = nil },
		"no holder classes":     func(g *ExchangeGuardConfig) { g.HolderClasses = nil },
		"unknown holder class":  func(g *ExchangeGuardConfig) { g.HolderClasses = []string{"no-such-class"} },
		"unknown holder type":   func(g *ExchangeGuardConfig) { g.HolderTypes = []string{"No Such Type"} },
		"sanctions as a holder": func(g *ExchangeGuardConfig) { g.HolderTypes = []string{"Sanctions"} },
		"bad source pattern":    func(g *ExchangeGuardConfig) { g.Sources = []string{"("} },
		"attribute-only label":  func(g *ExchangeGuardConfig) { g.LabelTypes = []string{"contract"} },
	} {
		mc := loadMethodConfig(t)
		withExchangeGuard(&mc)
		change(mc.ExchangeGuard)
		if _, err := compileMethod(mc); err == nil {
			t.Errorf("%s: compiled, want an error", name)
		}
	}
}

// TestExchangeGuardReportFloor is the live defect of 2026-11-30 at report
// level: a wallet whose one counterparty is an exchange hot wallet the provider
// also labels as money laundering. Without the guard the floor is 100 from
// Illegal Service; with it the wallet is scored as an exchange customer.
func TestExchangeGuardReportFloor(t *testing.T) {
	cp := at5Xinbi
	run := func(change func(*MethodConfig), extra ...map[string]any) map[string]any {
		chain := &fakeChain{
			assets: []map[string]any{usdtAssetRow("100000000000", "0", 1, 0)},
			edges: []map[string]any{
				edgeRow("in", cp, "100000000000", "100000000000", "100000000000", 1, [4]string{"1", "1", "100000000000", "100000000000"}, "aa"),
			},
		}
		rows := append([]map[string]any{
			{"label_type": "cex-hot-wallet", "label_value": "okx-hot-8", "source": srcVerified, "recorded_at": "2026-08-19 18:13:40"},
			{"label_type": "cex-hot-wallet", "label_value": "okx-hot", "source": srcOnDemand, "recorded_at": "2026-09-22 23:04:04"},
		}, extra...)
		tool := newTestToolWith(t, chain, &fakeLabels{rows: map[string][]map[string]any{cp: rows}}, change)
		res, err := tool.Invoke(context.Background(), chain, mustParams(t, tool, map[string]any{"chain": "tron", "address": at5Target}), "")
		if err != nil {
			t.Fatalf("Invoke: %v", err)
		}
		return decode(t, res)
	}
	laundering := map[string]any{"label_type": "money-laundering", "label_value": "money-laundering", "source": srcOnDemand, "recorded_at": "2026-11-30 08:40:12"}

	before := run(nil, laundering)["score"].(map[string]any)
	if before["direct_floor"].(float64) != 100 || before["value"].(float64) != 100 {
		t.Fatalf("without the guard: floor %v, score %v, want 100 and 100 (the defect)", before["direct_floor"], before["value"])
	}

	base := run(withExchangeGuard)["score"].(map[string]any)
	out := run(withExchangeGuard, laundering)
	score := out["score"].(map[string]any)
	for _, k := range []string{"value", "received_score", "sent_score", "direct_floor"} {
		if !sameScoreField(base[k], score[k]) {
			t.Errorf("%s: %v with the laundering row, %v without it", k, score[k], base[k])
		}
	}
	if score["direct_floor"].(float64) != 36 || score["value"].(float64) != 36 {
		t.Errorf("with the guard: floor %v, score %v, want 36 and 36", score["direct_floor"], score["value"])
	}
	if connByType(out, "Illegal Service") != nil {
		t.Errorf("an Illegal Service connection is left: %v", out["connections"])
	}
	conn := connByType(out, licenceUnknownType)
	if conn == nil || conn["entity"] != "okx" {
		t.Fatalf("no okx exchange connection: %v", out["connections"])
	}
	// The guarded label is still shown on the connection, as evidence.
	if s := fmt.Sprint(conn); !strings.Contains(s, "money-laundering") {
		t.Errorf("the guarded label is not shown on the connection: %v", conn)
	}
}

// TestExchangeGuardLeavesSanctionsAlone: with the guard on, a sanctioned
// counterparty that also carries an exchange label and the provider's
// laundering label still scores 100 and raises the direct sanctions flag.
func TestExchangeGuardLeavesSanctionsAlone(t *testing.T) {
	cp := at5Xinbi
	run := func(change func(*MethodConfig)) map[string]any {
		chain := &fakeChain{
			assets: []map[string]any{usdtAssetRow("100000000000", "0", 1, 0)},
			edges: []map[string]any{
				edgeRow("in", cp, "100000000000", "100000000000", "100000000000", 1, [4]string{"1", "1", "100000000000", "100000000000"}, "aa"),
			},
		}
		labels := &fakeLabels{rows: map[string][]map[string]any{cp: {
			{"label_type": "cex-hot-wallet", "label_value": "garantex-hot", "source": srcSweep, "recorded_at": "2026-01-01 00:00:00"},
			{"label_type": "sanctioned-entity", "label_value": "sanctioned-garantex", "source": "ofac", "recorded_at": "2026-01-01 00:00:00"},
			{"label_type": "money-laundering", "label_value": "money-laundering", "source": srcOnDemand, "recorded_at": "2026-01-01 00:00:00"},
		}}}
		tool := newTestToolWith(t, chain, labels, change)
		res, err := tool.Invoke(context.Background(), chain, mustParams(t, tool, map[string]any{"chain": "tron", "address": at5Target}), "")
		if err != nil {
			t.Fatalf("Invoke: %v", err)
		}
		return decode(t, res)
	}
	off, on := run(nil), run(withExchangeGuard)
	for _, out := range []map[string]any{off, on} {
		score := out["score"].(map[string]any)
		if score["value"].(float64) != 100 || score["direct_floor"].(float64) != 100 {
			t.Errorf("score %v, floor %v, want 100 and 100", score["value"], score["direct_floor"])
		}
		if ff, _ := score["direct_floor_from"].(map[string]any); ff == nil || ff["entity_type"] != "Sanctions" {
			t.Errorf("direct_floor_from = %v, want Sanctions", score["direct_floor_from"])
		}
	}
	if fmt.Sprint(off["flags"]) != fmt.Sprint(on["flags"]) {
		t.Errorf("flags differ with the guard:\n off %v\n on  %v", off["flags"], on["flags"])
	}
}
