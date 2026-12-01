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
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/googleapis/mcp-toolbox/internal/util"
)

var nativeDustRe = regexp.MustCompile(`Transfer_Currency_Native = 1 AND Transfer_Amount <= toUInt256\(([0-9]+)\)`)

// The native-dust bar of an Ethereum report is a USD bar at the price of ETH.
// Without one there is no price-based bar: the bar is native_dust_units, the
// fallback the statement documents, and never 5 USD at the report token's price
// (5 ETH on a USDT report).
func TestEthereumNativeDustNeedsTheETHPrice(t *testing.T) {
	usdt := ethTokenAssetRow(ethUSDT, "USDT", "5000000000", "0", 1, 0)
	other := ethTokenAssetRow(ethSpam, "TOK", "5000000000", "0", 1, 0)
	for _, c := range []struct {
		name   string
		asset  string
		row    map[string]any
		prices map[string]string
		err    error
		bar    string
		note   bool
	}{
		{"constant token price, no ETH price", ethUSDT, usdt, map[string]string{}, nil, "10", true},
		{"constant token price, ETH price unreadable", ethUSDT, usdt, nil, errors.New("unavailable"), "10", true},
		{"store token price, no ETH price", ethSpam, other, map[string]string{ethSpamKey: "2"}, nil, "10", true},
		{"no price at all", ethSpam, other, map[string]string{}, nil, "10", true},
		{"constant token price and an ETH price", ethUSDT, usdt, map[string]string{ethNativeKey: "2500"}, nil, "2000000000000000", false},
		{"native report, ETH price", "ETH", ethNativeAssetRow(oneETH, "0", 1, 0), map[string]string{ethNativeKey: "2500"}, nil, "2000000000000000", false},
		{"native report, no ETH price", "ETH", ethNativeAssetRow(oneETH, "0", 1, 0), map[string]string{}, nil, "10", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			eth := &fakeEthChain{prices: c.prices, priceErr: c.err, assets: []map[string]any{c.row}}
			out := ethInvoke(t, eth, map[string]any{"asset": c.asset})
			bars := map[string]bool{}
			for _, s := range eth.statements {
				for _, m := range nativeDustRe.FindAllStringSubmatch(s, -1) {
					bars[m[1]] = true
				}
			}
			if len(bars) != 1 || !bars[c.bar] {
				t.Errorf("native-dust bar = %v wei, want %s", bars, c.bar)
			}
			noted := false
			for _, n := range asStrings(out["params"].(map[string]any)["notes"]) {
				noted = noted || (strings.Contains(n, "no ETH price") && strings.Contains(n, "10 wei"))
			}
			if noted != c.note {
				t.Errorf("a note says which bar was used: %v, want %v (%v)", noted, c.note, out["params"].(map[string]any)["notes"])
			}
			checkNotesUserSafe(t, out)
		})
	}
}

// The deadline or a server limit on that one price read still stops the report,
// as at any other statement; only an unreadable price falls back.
func TestEthereumNativeDustPriceReadStopsTheReport(t *testing.T) {
	stop := util.BitqueryDatabaseErrorResponse(context.Background(), "fake", 500,
		[]byte("Code: 159. DB::Exception: Timeout exceeded: elapsed 50 seconds. (TIMEOUT_EXCEEDED) (version 26.8.7.19 (official build))"))
	eth := &fakeEthChain{priceErr: stop, assets: []map[string]any{ethTokenAssetRow(ethUSDT, "USDT", "5000000000", "0", 1, 0)}}
	tool := newEthPickTool(t, eth)
	if _, err := tool.Invoke(context.Background(), eth, mustParams(t, tool, map[string]any{"chain": "ethereum", "address": ethTarget, "asset": ethUSDT}), ""); err == nil {
		t.Error("a time limit on the ETH price read did not stop the report")
	}
}
