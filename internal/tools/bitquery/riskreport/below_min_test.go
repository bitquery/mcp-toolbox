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
	"strings"
	"testing"

	"github.com/googleapis/mcp-toolbox/internal/sources"
)

// The transfers of min_amount_usd or less are in no connection and not in the
// unattributed amount. A report of 2026-12-01 left out 89 % of what a wallet
// received and said so nowhere: the amount is below_min_amount, and with it the
// report adds up to the totals.
func TestBelowMinAmountIsShown(t *testing.T) {
	const other = "TB8hKVScKC9w8QnDnNKJyDwjAPf37rJQfB"
	// 26,718.631804 received, 23,862.646111 of it in small transfers; 1,000 sent, none of it.
	in, out := [4]string{"2", "394", "26718631804", "2855985693"}, [4]string{"1", "1", "1000000000", "1000000000"}
	okx := edgeRow("in", plainSender, "22709631804", "2716985693", "900000000", 393, in, "aa")
	okx["n_min"] = float64(7)
	tron := func() *fakeChain {
		return &fakeChain{
			assets: []map[string]any{usdtAssetRow("26718631804", "1000000000", 394, 1)},
			edges: []map[string]any{okx, edgeRow("in", other, "4009000000", "139000000", "139000000", 1, in, "bb"),
				edgeRow("out", plainSender, "1000000000", "1000000000", "1000000000", 1, out, "cc")},
		}
	}
	labels := func() *fakeLabels {
		return &fakeLabels{rows: map[string][]map[string]any{plainSender: {labelOf("cex-hot-wallet", "okx-hot-8", srcVerified)}}}
	}
	// adds checks each direction: the total is the connections, the unattributed
	// amount and what is left out.
	adds := func(name string, o map[string]any, decimals int) {
		t.Helper()
		sum := o["summary"].(map[string]any)
		below := o["below_min_amount"].(map[string]any)
		for d, v := range below {
			total := rawUnits(o["unattributed"].(map[string]any)[d].(string))
			total.Add(total, rawUnits(v.(string)))
			for _, c := range o["connections"].([]any) {
				total.Add(total, rawUnits(c.(map[string]any)[d].(string)))
			}
			if want := rawUnits(sum[d].(string)); total.Cmp(want) != 0 {
				t.Errorf("%s %s: connections, unattributed and left out add up to %s, the total is %s", name, d, formatUnits(total, decimals), sum[d])
			}
		}
	}
	run := func(chain *fakeChain, p map[string]any, change func(*MethodConfig)) map[string]any {
		args := map[string]any{"chain": "tron", "address": at5Target}
		for k, v := range p {
			args[k] = v
		}
		if change == nil {
			change = func(*MethodConfig) {}
		}
		return decode(t, invokeReport(t, newTestToolWith(t, chain, labels(), change), chain, args))
	}
	for _, view := range []string{"direct", "all"} {
		o := run(tron(), map[string]any{"view": view}, nil)
		if got := fmt.Sprint(o["below_min_amount"]); got != "map[received:23862.646111 sent:0.000000]" {
			t.Errorf("%s: below_min_amount %v", view, got)
		}
		adds(view, o, 6)
		// The floor's amount is every transfer, as before; what counts is beside it.
		ff := o["score"].(map[string]any)["direct_floor_from"].(map[string]any)
		if ff["amount"] != "22709.631804" || ff["transfers"] != float64(393) || ff["amount_above_min"] != "2716.985693" || ff["transfers_above_min"] != float64(7) {
			t.Errorf("%s: direct_floor_from %v", view, ff)
		}
	}
	// Past the counterparty limit the total still covers every counterparty.
	o := run(tron(), map[string]any{"view": "direct"}, func(mc *MethodConfig) { mc.Thresholds.CounterpartyLimit = 1 })
	if got := o["below_min_amount"].(map[string]any)["received"]; got != "23862.646111" {
		t.Errorf("below_min_amount %v", got)
	}
	// One side, and no bar: asked for, and without a price.
	if got := fmt.Sprint(run(tron(), map[string]any{"direction": "sent"}, nil)["below_min_amount"]); got != "map[sent:0.000000]" {
		t.Errorf("direction sent: %v", got)
	}
	if v, ok := run(tron(), map[string]any{"min_amount_usd": float64(0)}, nil)["below_min_amount"]; ok {
		t.Errorf("min_amount_usd 0: %v", v)
	}
	if v, ok := run(tron(), nil, func(mc *MethodConfig) { mc.AssetUSD = nil })["below_min_amount"]; ok {
		t.Errorf("no price: %v", v)
	}

	text := func(chain *fakeChain, format string, p map[string]any) string {
		args := map[string]any{"chain": "tron", "address": at5Target, "view": "direct"}
		for k, v := range p {
			args[k] = v
		}
		return textOf(t, newTestTool(t, chain, labels()), chain, args, format)
	}
	const line = "Left out (transfers of 100 USD or less, in no connection and not in the score): received 23862.646111, sent 0.000000 USDT.\n"
	if md := text(tron(), "markdown", nil); !strings.Contains(md, line) {
		t.Errorf("markdown:\n%s\nwant %q", md, line)
	}
	if md := text(tron(), "markdown", map[string]any{"min_amount_usd": 2.5}); !strings.Contains(md, "Left out (transfers of 2.5 USD or less, ") {
		t.Errorf("markdown:\n%s", md)
	}
	if doc, want := text(tron(), "csv", nil), "\"Sent, USDT\",1000.000000\n\"Received in transfers of 100 USD or less, USDT\",23862.646111\nNumber of txs,"; !strings.Contains(doc, want) {
		t.Errorf("csv:\n%s\nwant %q", doc, want)
	}
	if md := text(tron(), "markdown", map[string]any{"direction": "sent"}); strings.Contains(md, "Left out") {
		t.Errorf("nothing was left out:\n%s", md)
	}
	// Both sides in the csv.
	both := tron()
	both.assets = []map[string]any{usdtAssetRow("26718631804", "1050000000", 394, 2)}
	both.edges[2] = edgeRow("out", plainSender, "1050000000", "1000000000", "1000000000", 2, [4]string{"1", "2", "1050000000", "1000000000"}, "cc")
	if doc, want := text(both, "csv", nil), "\"Received in transfers of 100 USD or less, USDT\",23862.646111\n\"Sent in transfers of 100 USD or less, USDT\",50.000000\nNumber of txs,"; !strings.Contains(doc, want) {
		t.Errorf("csv:\n%s\nwant %q", doc, want)
	}
	// Nothing is above the bar: one line says it, the figure is in json.
	small := &fakeChain{assets: []map[string]any{usdtAssetRow("90000000", "0", 1, 0)},
		edges: []map[string]any{edgeRow("in", other, "90000000", "0", "90000000", 1, [4]string{"1", "1", "90000000", "0"}, "aa")}}
	if md := text(small, "markdown", nil); strings.Contains(md, "Left out") || !strings.Contains(md, "ll transfers are at or below min_amount_usd (100 USD), so no flow was scored") {
		t.Errorf("markdown:\n%s", md)
	}
	if got := fmt.Sprint(run(small, map[string]any{"view": "direct"}, nil)["below_min_amount"]); got != "map[received:90.000000 sent:0.000000]" {
		t.Errorf("below_min_amount %v", got)
	}

	// Ethereum.
	eth := &fakeEthChain{price: "2500", assets: []map[string]any{ethNativeAssetRow("6000000000000000000", "0", 5, 0)},
		edges: []map[string]any{edgeRow("in", ethPlain, "6000000000000000000", "4000000000000000000", "4000000000000000000", 5,
			[4]string{"1", "5", "6000000000000000000", "4000000000000000000"}, "aa")}}
	o = ethInvoke(t, eth, map[string]any{"asset": "ETH"})
	if got := fmt.Sprint(o["below_min_amount"]); got != "map[received:2.000000000000000000 sent:0.000000000000000000]" {
		t.Errorf("ethereum: %v", got)
	}
	adds("ethereum", o, 18)

	// Bitcoin: the shares of the transactions that were read, so it does not say
	// transfers, and change and fees are in no part of it.
	btc := btcSampleChain()
	btc.inputs[btcTxKey{Block: 100, TxIndex: 5}] = []map[string]any{
		btcPartRowM(100, 5, btcExch, "0.99950000", "1.00000000", ""), btcPartRowM(100, 5, btcPlain, "0.00050000", "1.00000000", "")}
	tool := newBtcTestTool(t, btc, btcSampleLabels())
	args := map[string]any{"chain": "bitcoin", "address": btcTarget}
	var src sources.Source = btc
	o = decode(t, invokeReport(t, tool, src, args))
	if got := fmt.Sprint(o["below_min_amount"]); got != "map[received:0.00050000 sent:0.00000000]" {
		t.Errorf("bitcoin: %v", got)
	}
	if md, want := textOf(t, tool, src, args, "markdown"), "Left out (shares of 100 USD or less in the transactions read, in no connection and not in the score): received 0.00050000, sent 0.00000000 BTC.\n"; !strings.Contains(md, want) {
		t.Errorf("bitcoin markdown:\n%s\nwant %q", md, want)
	}
}
