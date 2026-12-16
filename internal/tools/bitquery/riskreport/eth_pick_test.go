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
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/googleapis/mcp-toolbox/internal/util"
)

// The default report asset on Ethereum (no asset given), and the pins that keep
// the Tron and Bitcoin defaults as they are.

const (
	ethSpam  = "0x9999999999999999999999999999999999999999" // an airdropped token with no price
	ethSpam2 = "0x8888888888888888888888888888888888888888"

	ethNativeKey = "" // the price store's key of native ETH
	ethSpamKey   = "9999999999999999999999999999999999999999"

	oneETH = "1000000000000000000"
)

// spamAssetRow is a token many wallets are sent unasked: a huge amount in 18
// decimals, more transfers than anything else, and no price.
func spamAssetRow(contract string, nIn int) map[string]any {
	r := ethTokenAssetRow(contract, "Visit-Claim.example", "900000000000000000000000000000", "0", nIn, 0)
	r["Decimals"] = float64(18)
	return r
}

// ethSequence names the Ethereum statements in the order they were sent: the
// price reads carry the store key they ask for.
func ethSequence(statements []string) []string {
	var out []string
	for _, s := range statements {
		switch {
		case strings.Contains(s, "prices_eth_dict"):
			out = append(out, "price:"+ethPriceKeyRe.FindStringSubmatch(s)[1])
		case strings.Contains(s, "AS Dir_Counterparties"):
			out = append(out, "counterparties")
		case strings.Contains(s, "GROUP BY Native, SC"):
			out = append(out, "assets")
		default:
			out = append(out, "?")
		}
	}
	return out
}

// pickNotes are the notes about how the report asset was chosen.
func pickNotes(out map[string]any) []string {
	var got []string
	for _, n := range asStrings(out["params"].(map[string]any)["notes"]) {
		if strings.Contains(n, "no asset was given") {
			got = append(got, n)
		}
	}
	return got
}

// newEthPickTool is the Ethereum test tool with the constants the installed
// configuration gives the chain: the three dollar stablecoins, and no price for
// native ETH.
func newEthPickTool(t *testing.T, eth *fakeEthChain) Tool {
	t.Helper()
	return newEthTestToolWith(t, eth, &fakeLabels{}, func(mc *MethodConfig) {
		mc.AssetUSD["ethereum"] = map[string]float64{
			ethUSDT: 1,
			"0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48": 1, // USDC
			"0x6b175474e89094c44da98b954eedeac495271d0f": 1, // DAI
		}
	})
}

func ethInvoke(t *testing.T, eth *fakeEthChain, p map[string]any) map[string]any {
	t.Helper()
	tool := newEthPickTool(t, eth)
	args := map[string]any{"chain": "ethereum", "address": ethTarget}
	for k, v := range p {
		args[k] = v
	}
	res, err := tool.Invoke(context.Background(), eth, mustParams(t, tool, args), "")
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	return decode(t, res)
}

func reportAsset(out map[string]any) string {
	return out["summary"].(map[string]any)["asset"].(map[string]any)["asset"].(string)
}

// The reported defect: a wallet whose only priced asset is native ETH got a
// spam airdrop token as its default report asset, because ETH had no price when
// the asset was picked and the pick fell to the most transfers.
func TestEthereumDefaultAssetIsNotSpam(t *testing.T) {
	eth := &fakeEthChain{
		prices: map[string]string{ethNativeKey: "2500"},
		assets: []map[string]any{
			spamAssetRow(ethSpam, 40),
			spamAssetRow(ethSpam2, 12),
			ethNativeAssetRow("80046000000000000000000", "79000000000000000000000", 2, 1),
		},
	}
	out := ethInvoke(t, eth, nil)
	if got := reportAsset(out); got != "ETH" {
		t.Errorf("default report asset = %q, want ETH", got)
	}
	if usd, _ := out["params"].(map[string]any)["usd_conversion"].(string); !strings.HasPrefix(usd, "store: 1 ETH = 2500 USD") {
		t.Errorf("usd_conversion = %q, want the ETH store price", usd)
	}
	// ETH needs no price to beat tokens that have none: the only price read is
	// the one the report makes for its own asset.
	if got, want := ethSequence(eth.statements), []string{"assets", "price:", "counterparties"}; !slices.Equal(got, want) {
		t.Errorf("statements = %q, want %q", got, want)
	}
	if n := pickNotes(out); len(n) != 0 {
		t.Errorf("a priced pick carries a pick note: %q", n)
	}
}

// Native ETH is weighed in USD, at the store price, against the assets with a
// constant price, and the price is read once: the pick adds no statement.
func TestEthereumDefaultAssetWeighsNative(t *testing.T) {
	usdt := func(raw string, nIn int) map[string]any {
		return ethTokenAssetRow(ethUSDT, "USDT", raw, "0", nIn, 0)
	}
	// The cases whose pick moved nothing while the spam did: the report says so.
	empty := map[string]bool{"ETH transfers of zero value, spam": true, "more ETH transfers of zero value, spam": true, "zero-value USDT only, and spam": true}
	for _, c := range []struct {
		name   string
		assets []map[string]any
		want   string
	}{
		{"more ETH than USDT", []map[string]any{usdt("50000000", 9), ethNativeAssetRow("100000000000000000000", "0", 2, 0)}, "ETH"},
		{"more USDT than ETH", []map[string]any{ethNativeAssetRow(oneETH, "0", 9, 0), usdt("1000000000000", 2)}, ethUSDT},
		{"more USDT than ETH, only sent", []map[string]any{ethNativeAssetRow(oneETH, "0", 9, 0), ethTokenAssetRow(ethUSDT, "USDT", "0", "1000000000000", 0, 2)}, ethUSDT},
		{"sent ETH counts as received ETH does", []map[string]any{usdt("3000000000", 9), ethNativeAssetRow(oneETH, oneETH, 1, 1)}, "ETH"},
		{"spam beside both", []map[string]any{spamAssetRow(ethSpam, 40), usdt("50000000", 9), ethNativeAssetRow(oneETH, "0", 2, 0)}, "ETH"},
		// 1 ETH at 2500 against 2500 USDT: the assets statement lists the asset
		// with more transfers first, and that one is kept.
		{"a tie keeps the asset with more transfers, USDT", []map[string]any{usdt("2500000000", 9), ethNativeAssetRow(oneETH, "0", 2, 0)}, ethUSDT},
		{"a tie keeps the asset with more transfers, ETH", []map[string]any{ethNativeAssetRow(oneETH, "0", 9, 0), usdt("2500000000", 2)}, "ETH"},
		// Zero-value USDT transfers are address poisoning, not turnover.
		{"zero-value USDT transfers", []map[string]any{usdt("0", 50), ethNativeAssetRow("1", "0", 1, 0)}, "ETH"},
		{"USDT and spam, no ETH", []map[string]any{spamAssetRow(ethSpam, 40), usdt("5000000", 1)}, ethUSDT},
		// Whatever it is worth, ETH is not passed over for a token with no price,
		// and it does not beat an asset that moved something.
		{"ETH transfers of zero value, spam", []map[string]any{spamAssetRow(ethSpam, 40), ethNativeAssetRow("0", "0", 2, 0)}, "ETH"},
		{"more ETH transfers of zero value, spam", []map[string]any{ethNativeAssetRow("0", "0", 50, 0), spamAssetRow(ethSpam, 40)}, "ETH"},
		{"ETH transfers of zero value, USDT", []map[string]any{ethNativeAssetRow("0", "0", 50, 0), usdt("1", 1)}, ethUSDT},
		// Nothing moved in either: as before, the first of the assets with a price.
		{"zero-value USDT only, and spam", []map[string]any{spamAssetRow(ethSpam, 40), usdt("0", 5)}, ethUSDT},
		// No transfers in the window: the row is there for the balance only.
		{"ETH outside the window", []map[string]any{usdt("5000000", 1), ethNativeAssetRow("0", "0", 0, 0)}, ethUSDT},
	} {
		t.Run(c.name, func(t *testing.T) {
			eth := &fakeEthChain{prices: map[string]string{ethNativeKey: "2500"}, assets: c.assets}
			out := ethInvoke(t, eth, nil)
			if got := reportAsset(out); got != c.want {
				t.Errorf("default report asset = %q, want %q", got, c.want)
			}
			if got, want := ethSequence(eth.statements), []string{"assets", "price:", "counterparties"}; !slices.Equal(got, want) {
				t.Errorf("statements = %q, want %q", got, want)
			}
			// The store price used in the pick does not become a constant.
			usd, _ := out["params"].(map[string]any)["usd_conversion"].(string)
			if c.want == "ETH" && !strings.HasPrefix(usd, "store: 1 ETH = 2500 USD") {
				t.Errorf("usd_conversion = %q, want the ETH store price", usd)
			}
			n := pickNotes(out)
			if empty[c.name] {
				if len(n) != 1 || !strings.Contains(n[0], "moved nothing of") {
					t.Errorf("a pick that moved nothing carries the notes %q, want one that says so", n)
				}
			} else if len(n) != 0 {
				t.Errorf("a priced pick carries a pick note: %q", n)
			}
		})
	}
}

// Without an ETH price nothing is compared by raw amount: an asset with a
// constant price is kept, as before, and the report says ETH was not weighed;
// with no such asset ETH is still preferred to a token that has no price. A
// failed price read is not repeated: each statement is billed.
func TestEthereumDefaultAssetNoPrice(t *testing.T) {
	spamAndETH := []map[string]any{spamAssetRow(ethSpam, 40), ethNativeAssetRow(oneETH, "0", 2, 0)}
	usdtAndETH := []map[string]any{spamAssetRow(ethSpam, 40), ethTokenAssetRow(ethUSDT, "USDT", "5000000", "0", 1, 0),
		ethNativeAssetRow("9000000000000000000000", "0", 2, 0)}
	// Poisoning sends zero-value USDT transfers: USDT that did not move is nothing
	// to prefer over ETH.
	poisonedETH := []map[string]any{ethTokenAssetRow(ethUSDT, "USDT", "0", "0", 50, 0), ethNativeAssetRow(oneETH, "0", 2, 0)}
	sentETH := []map[string]any{spamAssetRow(ethSpam, 40), ethNativeAssetRow("0", oneETH, 0, 2)}
	for _, c := range []struct {
		name   string
		assets []map[string]any
		err    error
		want   string
		note   bool
	}{
		{"missing, ETH and zero-value USDT", poisonedETH, nil, "ETH", false},
		{"missing, ETH only sent and spam", sentETH, nil, "ETH", false},
		{"missing, ETH and spam", spamAndETH, nil, "ETH", false},
		{"unreadable, ETH and spam", spamAndETH, errors.New("unavailable"), "ETH", false},
		{"missing, ETH and USDT", usdtAndETH, nil, ethUSDT, true},
		{"unreadable, ETH and USDT", usdtAndETH, errors.New("unavailable"), ethUSDT, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			eth := &fakeEthChain{prices: map[string]string{}, priceErr: c.err, assets: c.assets}
			out := ethInvoke(t, eth, nil)
			if got := reportAsset(out); got != c.want {
				t.Errorf("default report asset = %q, want %q", got, c.want)
			}
			if got, want := ethSequence(eth.statements), []string{"assets", "price:", "counterparties"}; !slices.Equal(got, want) {
				t.Errorf("statements = %q, want %q", got, want)
			}
			if n := pickNotes(out); (len(n) == 1) != c.note || (c.note && !strings.Contains(n[0], "ETH price")) {
				t.Errorf("pick notes = %q, want one about the ETH price: %v", n, c.note)
			}
			usd, _ := out["params"].(map[string]any)["usd_conversion"].(string)
			if c.want == "ETH" && !strings.HasPrefix(usd, "none: no USD price") {
				t.Errorf("usd_conversion = %q, want none", usd)
			}
			if floor := out["score"].(map[string]any)["direct_floor"].(float64); floor != 0 {
				t.Errorf("direct_floor = %v, want 0", floor)
			}
			checkNotesUserSafe(t, out)
		})
	}

	// The deadline, the server's time limit or the row budget stops the report,
	// as at any other statement.
	stop := util.BitqueryDatabaseErrorResponse(context.Background(), "fake", 500,
		[]byte("Code: 159. DB::Exception: Timeout exceeded: elapsed 50 seconds. (TIMEOUT_EXCEEDED) (version 26.8.7.19 (official build))"))
	eth := &fakeEthChain{prices: map[string]string{}, priceErr: stop, assets: usdtAndETH}
	tool := newEthPickTool(t, eth)
	if _, err := tool.Invoke(context.Background(), eth, mustParams(t, tool, map[string]any{"chain": "ethereum", "address": ethTarget}), ""); err == nil {
		t.Error("a time limit on the price read did not stop the report")
	}
	if got, want := ethSequence(eth.statements), []string{"assets", "price:"}; !slices.Equal(got, want) {
		t.Errorf("statements = %q, want %q", got, want)
	}
}

// An address that moved only tokens without a price still gets its report, on
// the token with the most transfers, and the report says how it was chosen.
func TestEthereumDefaultAssetSpamOnly(t *testing.T) {
	eth := &fakeEthChain{prices: map[string]string{ethNativeKey: "2500"},
		assets: []map[string]any{spamAssetRow(ethSpam, 40), spamAssetRow(ethSpam2, 12)}}
	out := ethInvoke(t, eth, nil)
	if got := reportAsset(out); got != ethSpam {
		t.Errorf("default report asset = %q, want the token with the most transfers", got)
	}
	if got, want := ethSequence(eth.statements), []string{"assets", "price:" + ethSpamKey, "price:", "counterparties"}; !slices.Equal(got, want) {
		t.Errorf("statements = %q, want %q", got, want)
	}
	if n := pickNotes(out); len(n) != 1 || !strings.Contains(n[0], "most transfers") || !strings.Contains(n[0], "given and the address has no transfers of ETH") {
		t.Errorf("pick notes = %q, want one that says the asset was chosen by transfers", n)
	}
	checkNotesUserSafe(t, out)

	// An asset list cut at its limit cannot say ETH did not move: only that it is
	// not among the assets read.
	var many []map[string]any
	for i := 1; i <= 200; i++ {
		many = append(many, spamAssetRow(fmt.Sprintf("0x%040x", i), 300-i))
	}
	out = ethInvoke(t, &fakeEthChain{prices: map[string]string{ethNativeKey: "2500"}, assets: many}, nil)
	if n := pickNotes(out); len(n) != 1 || strings.Contains(n[0], "the address has no transfers") || !strings.Contains(n[0], "among the 200 assets") {
		t.Errorf("pick notes on a cut asset list = %q", n)
	}
	checkNotesUserSafe(t, out)
}

// An asset the caller asked for is reported on whatever else the address moved,
// with the statements it always took and no word about a choice.
func TestEthereumExplicitAssetIsUnaffected(t *testing.T) {
	assets := []map[string]any{spamAssetRow(ethSpam, 40), ethTokenAssetRow(ethUSDT, "USDT", "5000000", "0", 3, 0),
		ethNativeAssetRow("9000000000000000000000", "0", 2, 0)}
	for _, c := range []struct {
		asset, want string
		seq         []string
	}{
		{ethSpam, ethSpam, []string{"assets", "price:" + ethSpamKey, "price:", "counterparties"}},
		{ethUSDT, ethUSDT, []string{"assets", "price:", "counterparties"}},
		{"ETH", "ETH", []string{"assets", "price:", "counterparties"}},
	} {
		eth := &fakeEthChain{prices: map[string]string{ethNativeKey: "2500"}, assets: assets}
		out := ethInvoke(t, eth, map[string]any{"asset": c.asset})
		if got := reportAsset(out); got != c.want {
			t.Errorf("asset %s: report asset = %q", c.asset, got)
		}
		if got := ethSequence(eth.statements); !slices.Equal(got, c.seq) {
			t.Errorf("asset %s: statements = %q, want %q", c.asset, got, c.seq)
		}
		if n := pickNotes(out); len(n) != 0 {
			t.Errorf("asset %s: pick notes = %q", c.asset, n)
		}
	}
}

// An address with nothing in the window gets a report that says so, and no price
// or counterparty is read (it was refused until BIT-16383).
func TestEthereumDefaultAssetNoTransfers(t *testing.T) {
	for _, assets := range [][]map[string]any{
		nil,
		{ethNativeAssetRow("0", "0", 0, 0), ethTokenAssetRow(ethUSDT, "USDT", "0", "0", 0, 0)},
	} {
		eth := &fakeEthChain{prices: map[string]string{ethNativeKey: "2500"}, assets: assets}
		tool := newEthPickTool(t, eth)
		res, err := tool.Invoke(context.Background(), eth, mustParams(t, tool, map[string]any{"chain": "ethereum", "address": ethTarget}), "")
		if err != nil {
			t.Fatalf("Invoke: %v", err)
		}
		out := decode(t, res)
		if out["params"].(map[string]any)["no_transfers_in_window"] != true {
			t.Errorf("params %v", out["params"])
		}
		// The default view all runs the direct view here, and the report says so.
		if noteWith(notesOf(out), "multi-hop tracing is not available on ethereum") == "" {
			t.Errorf("notes %q", notesOf(out))
		}
		if got, want := ethSequence(eth.statements), []string{"assets"}; !slices.Equal(got, want) {
			t.Errorf("statements = %q, want %q", got, want)
		}
	}
}

// The Tron default does not change: TRX is not weighed against the constants,
// and with none of them the most transfers win, a token over TRX included.
func TestTronDefaultAssetIsUnchanged(t *testing.T) {
	const token = "TB8hKVScKC9w8QnDnNKJyDwjAPf37rJQfB"
	tokenRow := func(nIn int) map[string]any {
		r := usdtAssetRow("900000000000", "0", nIn, 0)
		r["Contract"], r["Symbol"] = token, "AIRDROP"
		return r
	}
	for _, c := range []struct {
		name   string
		assets []map[string]any
		want   string
		seq    []string
		usd    string
	}{
		{"USDT over any amount of TRX", []map[string]any{trxAssetRow("900000000000000", "0", 50, 0), usdtAssetRow("1000000", "0", 1, 0)},
			usdtContract, []string{"assets", "counterparties"}, "constant: 1 USDT = 1 USD"},
		{"most transfers, the token over TRX", []map[string]any{tokenRow(40), trxAssetRow("900000000000000", "0", 2, 0)},
			token, []string{"assets", "price:token", "counterparties"}, "store: 1 AIRDROP = 0.33 USD"},
		{"most transfers, TRX over the token", []map[string]any{trxAssetRow("900000000000000", "0", 40, 0), tokenRow(2)},
			"TRX", []string{"assets", "price:TRX", "counterparties"}, "store: 1 TRX = 0.33 USD"},
		{"TRX only", []map[string]any{trxAssetRow("1000000000", "0", 1, 0)},
			"TRX", []string{"assets", "price:TRX", "counterparties"}, "store: 1 TRX = 0.33 USD"},
	} {
		t.Run(c.name, func(t *testing.T) {
			chain := &fakeChain{price: "0.33075464", assets: c.assets}
			tool := newTestTool(t, chain, &fakeLabels{})
			res, err := tool.Invoke(context.Background(), chain, mustParams(t, tool, map[string]any{"chain": "tron", "address": at5Target}), "")
			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}
			out := decode(t, res)
			if got := reportAsset(out); got != c.want {
				t.Errorf("default report asset = %q, want %q", got, c.want)
			}
			if usd, _ := out["params"].(map[string]any)["usd_conversion"].(string); !strings.HasPrefix(usd, c.usd) {
				t.Errorf("usd_conversion = %q, want %q", usd, c.usd)
			}
			if n := pickNotes(out); len(n) != 0 {
				t.Errorf("pick notes on tron = %q", n)
			}
			var seq []string
			for _, s := range chain.statements {
				switch {
				case strings.Contains(s, "dictGetOrNull") && strings.Contains(s, "cityHash64('0')"):
					seq = append(seq, "price:TRX")
				case strings.Contains(s, "dictGetOrNull"):
					seq = append(seq, "price:token")
				case strings.Contains(s, "GROUP BY Native, SC, AssetId"):
					seq = append(seq, "assets")
				case strings.Contains(s, "AS Dir_Counterparties"):
					seq = append(seq, "counterparties")
				default:
					seq = append(seq, "?")
				}
			}
			if !slices.Equal(seq, c.seq) {
				t.Errorf("statements = %q, want %q", seq, c.seq)
			}
		})
	}
}

// The pick itself, as Tron and Bitcoin call it: the prices given and nothing
// else decide, and without one the transfers do.
func TestPickAssetIsUnchanged(t *testing.T) {
	row := func(key string, native bool, recv int64, n int64) assetRow {
		return assetRow{asset: tronAsset{Key: key, Native: native, Decimals: 6}, recv: big.NewInt(recv), sent: new(big.Int), nIn: n}
	}
	trx, usdt, junk := row("TRX", true, 9e15, 2), row(usdtContract, false, 1e6, 1), row("junk", false, 9e17, 40)
	prices := map[string]float64{usdtContract: 1}
	for _, c := range []struct {
		name string
		rows []assetRow
		want string
	}{
		{"priced first", []assetRow{junk, trx, usdt}, usdtContract},
		{"no price: most transfers", []assetRow{trx, junk}, "junk"},
		{"one asset", []assetRow{trx}, "TRX"},
	} {
		if a, _, ok := pickAsset(assetsResult{rows: c.rows}, request{chain: "tron"}, prices); !ok || a.Key != c.want {
			t.Errorf("%s: picked %q (%v), want %q", c.name, a.Key, ok, c.want)
		}
	}
	if _, _, ok := pickAsset(assetsResult{}, request{chain: "tron"}, prices); ok {
		t.Error("picked an asset of an address with none")
	}
}

// The Bitcoin default does not change: BTC is its one asset, priced once, and
// nothing is said about a choice.
func TestBitcoinDefaultAssetIsUnchanged(t *testing.T) {
	btc := btcSampleChain()
	tool := newBtcTestTool(t, btc, &fakeLabels{})
	res, err := tool.Invoke(context.Background(), btc, mustParams(t, tool, map[string]any{"chain": "bitcoin", "address": btcTarget}), "")
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	out := decode(t, res)
	if got := reportAsset(out); got != "BTC" {
		t.Errorf("default report asset = %q, want BTC", got)
	}
	prices := 0
	for _, s := range btc.statements {
		if strings.Contains(s, "dictHas('market_price'") {
			prices++
		}
	}
	if prices != 1 {
		t.Errorf("%d price statements, want 1", prices)
	}
	if n := pickNotes(out); len(n) != 0 {
		t.Errorf("pick notes on bitcoin = %q", n)
	}
}

// ethPriceKeyRe finds the key a price read of the ETH store asks for.
var ethPriceKeyRe = regexp.MustCompile(`cityHash64\('([^']*)'\)`)

// ETH is the default when no asset with a constant price moved, even when the
// address's main business is a token that has none (a large WBTC wallet that
// uses ETH for gas). The report says so when the address sent such a token;
// tokens it only received, as an airdrop is, are no reason for a note.
func TestEthereumDefaultAssetNotesOtherTokens(t *testing.T) {
	const wbtc = "0x2260fac5e5542a773aa44fbcfedf7c193bc2c599"
	sentToken := ethTokenAssetRow(wbtc, "WBTC", "90000000000", "80000000000", 30, 25)
	receivedOnly := spamAssetRow(ethSpam, 40)
	gas := ethNativeAssetRow("3000000000000000000", "1000000000000000000", 4, 20)
	for _, tc := range []struct {
		name  string
		extra map[string]any
		want  bool
	}{
		{"a token the address sent", sentToken, true},
		{"a token it only received", receivedOnly, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eth := &fakeEthChain{prices: map[string]string{ethNativeKey: "2500"}, assets: []map[string]any{tc.extra, gas}}
			out := ethInvoke(t, eth, nil)
			if got := reportAsset(out); got != "ETH" {
				t.Fatalf("default report asset = %q, want ETH", got)
			}
			notes := pickNotes(out)
			if got := len(notes) == 1 && strings.Contains(notes[0], "set asset"); got != tc.want {
				t.Errorf("notes about the pick = %q, want a note: %v", notes, tc.want)
			}
		})
	}
}

// The pick can land on an asset of which the address moved nothing: a contract
// call carries no ether, and address poisoning sends zero of a stablecoin. A token
// without a constant price still does not displace it (its issuer can forge the
// transfers, sent ones too), but the empty report must say what it is.
func TestEthereumDefaultAssetMovedNothing(t *testing.T) {
	token := ethTokenAssetRow(ethSpam, "REAL", "5000000000", "4000000000", 9, 9)
	airdrop := spamAssetRow(ethSpam, 9)
	zeroETH, zeroUSDT := ethNativeAssetRow("0", "0", 0, 90), ethTokenAssetRow(ethUSDT, "USDT", "0", "0", 30, 0)
	for _, c := range []struct {
		name   string
		assets []map[string]any
		want   string
		note   string
	}{
		{"zero ETH, a token moved both ways", []map[string]any{token, zeroETH}, "ETH", "moved nothing of ETH"},
		{"zero ETH, a token only received", []map[string]any{zeroETH, airdrop}, "ETH", "moved nothing of ETH"},
		{"zero USDT, a token moved", []map[string]any{zeroUSDT, token}, ethUSDT, "moved nothing of USDT"},
		{"zero USDT, ETH moved", []map[string]any{zeroUSDT, ethNativeAssetRow(oneETH, "0", 1, 0)}, "ETH", ""},
		{"nothing moved at all", []map[string]any{zeroETH}, "ETH", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := ethInvoke(t, &fakeEthChain{prices: map[string]string{ethNativeKey: "2500"}, assets: c.assets}, nil)
			if got := reportAsset(out); got != c.want {
				t.Errorf("report asset = %q, want %q", got, c.want)
			}
			n := pickNotes(out)
			switch {
			case c.note == "" && len(n) != 0:
				t.Errorf("notes = %q, want none", n)
			case c.note != "" && (len(n) != 1 || !strings.Contains(n[0], c.note) || !strings.Contains(n[0], "set asset")):
				t.Errorf("notes = %q, want one with %q", n, c.note)
			}
			checkNotesUserSafe(t, out)
		})
	}
}
