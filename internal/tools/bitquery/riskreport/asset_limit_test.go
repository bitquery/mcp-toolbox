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
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// limitedSource answers the assets statement of either chain as the server
// does: the rows in the statement's order, cut at its LIMIT. Everything else
// goes to the wrapped source.
type limitedSource struct {
	httpSource
	all    []map[string]any
	orders []string // the ORDER BY of each assets statement
	answer func([]map[string]any)
}

var (
	assetsOrderRe = regexp.MustCompile(`(?m)^ORDER BY (.*)\nLIMIT ([0-9]+)$`)
	firstTermRe   = regexp.MustCompile(`^\(?(.*?)\)? DESC, n_in \+ n_out DESC, `)
	equalsRe      = regexp.MustCompile(`(Native|Contract|AssetId) = (?:'([^']*)'|([0-9]+))`)
)

func (f *limitedSource) RunRequest(ctx context.Context, req *http.Request) (any, error) {
	body, _ := io.ReadAll(req.Body)
	s := string(body)
	if strings.Contains(s, "GROUP BY Native, SC") {
		m := assetsOrderRe.FindStringSubmatch(s)
		limit, _ := strconv.Atoi(m[2])
		f.orders = append(f.orders, m[1])
		first := func(map[string]any) bool { return false }
		if t := firstTermRe.FindStringSubmatch(m[1]); t != nil && !strings.HasPrefix(m[1], "n_in") {
			eq := equalsRe.FindAllStringSubmatch(t[1], -1)
			first = func(r map[string]any) bool {
				for _, e := range eq {
					if asStr(r[e[1]]) != e[2]+e[3] {
						return false
					}
				}
				return len(eq) > 0
			}
		}
		rows := slices.Clone(f.all)
		sort.SliceStable(rows, func(i, j int) bool {
			a, b := rows[i], rows[j]
			if fa, fb := first(a), first(b); fa != fb {
				return fa
			}
			if na, nb := asInt(a["n_in"])+asInt(a["n_out"]), asInt(b["n_in"])+asInt(b["n_out"]); na != nb {
				return na > nb
			}
			if ca, cb := asStr(a["Contract"]), asStr(b["Contract"]); ca != cb {
				return ca < cb
			}
			return asStr(a["AssetId"]) < asStr(b["AssetId"])
		})
		f.answer(rows[:min(limit, len(rows))])
	}
	req.Body = io.NopCloser(strings.NewReader(s))
	return f.httpSource.RunRequest(ctx, req)
}

// manyTronAssets are n tokens with n+1 … 2 transfers each.
func manyTronAssets(t *testing.T, n int) []map[string]any {
	t.Helper()
	var out []map[string]any
	for i := 1; i <= n; i++ {
		r := usdtAssetRow("1000000", "0", n+2-i, 0)
		r["Contract"], r["Symbol"] = synth(t, "Tok", i), fmt.Sprintf("T%d", i)
		out = append(out, r)
	}
	return out
}

func trc10AssetRow(id string, nIn int) map[string]any {
	r := usdtAssetRow("1000000", "0", nIn, 0)
	r["Contract"], r["AssetId"], r["Symbol"] = "", id, "TTEN"
	return r
}

func runTronAssets(t *testing.T, all []map[string]any, asset string) (map[string]any, *limitedSource, *fakeChain, error) {
	t.Helper()
	chain := &fakeChain{price: "1", edges: []map[string]any{
		edgeRow("in", plainSender, "1000000", "1000000", "1000000", 1, [4]string{"1", "1", "1000000", "1000000"}, "aa")}}
	tool := newTestTool(t, chain, &fakeLabels{})
	src := &limitedSource{httpSource: chain, all: all, answer: func(r []map[string]any) { chain.assets = r }}
	tool.chains["tron"] = src
	res, err := tool.Invoke(context.Background(), chain, mustParams(t, tool, map[string]any{"chain": "tron", "address": at5Target, "asset": asset}), "")
	if err != nil {
		return nil, src, chain, err
	}
	return decode(t, res), src, chain, nil
}

func summaryAssets(out map[string]any) []string {
	var got []string
	for _, a := range out["summary"].(map[string]any)["assets"].([]any) {
		got = append(got, a.(map[string]any)["asset"].(string))
	}
	return got
}

// The assets statement reads the 200 assets with the most transfers. The asset
// the caller asked for is always among them, so a report on it is never refused
// with "no transfers of asset …" while the address has some.
func TestTronRequestedAssetOutsideTheLimit(t *testing.T) {
	many := manyTronAssets(t, 250)
	for _, c := range []struct {
		name, asset, want string
		row               map[string]any
	}{
		{"a contract", synth(t, "Req", 1), synth(t, "Req", 1), func() map[string]any {
			r := usdtAssetRow("1000000", "0", 1, 0)
			r["Contract"], r["Symbol"] = synth(t, "Req", 1), "REQ"
			return r
		}()},
		{"TRX", "TRX", "TRX", trxAssetRow("1000000", "0", 1, 0)},
		{"a TRC-10 id", "1002000", "trc10:1002000", trc10AssetRow("1002000", 1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, src, chain, err := runTronAssets(t, append(slices.Clone(many), c.row), c.asset)
			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}
			if got := reportAsset(out); got != c.want {
				t.Errorf("report asset = %q, want %q", got, c.want)
			}
			if n := len(src.orders); n != 1 {
				t.Errorf("%d assets statements, want 1", n)
			}
			if n := strings.Count(strings.Join(chain.statements, "\n"), "AS Dir_Counterparties"); n != 1 {
				t.Errorf("%d counterparty statements, want 1", n)
			}
			// The list is still the largest by transfers: the asset asked for is
			// in summary.asset, not pushed to the head of the list.
			sum := out["summary"].(map[string]any)
			if got := summaryAssets(out); got[0] != many[0]["Contract"] || slices.Contains(got, c.want) {
				t.Errorf("summary.assets = %v", got)
			}
			if sum["assets_truncated"] != true || sum["assets_total"] != float64(200) {
				t.Errorf("assets_truncated = %v, assets_total = %v", sum["assets_truncated"], sum["assets_total"])
			}
		})
	}
}

func TestEthereumRequestedAssetOutsideTheLimit(t *testing.T) {
	var many []map[string]any
	for i := 1; i <= 250; i++ {
		many = append(many, spamAssetRow(fmt.Sprintf("0x%040x", i), 300-i))
	}
	for _, c := range []struct {
		name, asset, want string
		row               map[string]any
	}{
		{"a contract", ethUSDT, ethUSDT, ethTokenAssetRow(ethUSDT, "USDT", "5000000", "0", 1, 0)},
		{"a contract in upper case", "0x" + strings.ToUpper(ethUSDT[2:]), ethUSDT, ethTokenAssetRow(ethUSDT, "USDT", "5000000", "0", 1, 0)},
		{"ETH", "ETH", "ETH", ethNativeAssetRow(oneETH, "0", 1, 0)},
	} {
		t.Run(c.name, func(t *testing.T) {
			eth := &fakeEthChain{price: "2500"}
			tool := newEthPickTool(t, eth)
			src := &limitedSource{httpSource: eth, all: append(slices.Clone(many), c.row), answer: func(r []map[string]any) { eth.assets = r }}
			tool.chains["ethereum"] = src
			res, err := tool.Invoke(context.Background(), eth, mustParams(t, tool, map[string]any{"chain": "ethereum", "address": ethTarget, "asset": c.asset}), "")
			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}
			out := decode(t, res)
			if got := reportAsset(out); got != c.want {
				t.Errorf("report asset = %q, want %q", got, c.want)
			}
			if n := strings.Count(strings.Join(eth.statements, "\n"), "GROUP BY Native, SC"); n != 1 {
				t.Errorf("%d assets statements, want 1", n)
			}
			if got := summaryAssets(out); got[0] != many[0]["Contract"] {
				t.Errorf("summary.assets begins with %q, want the asset with the most transfers", got[0])
			}
		})
	}
}

// The order of the assets is the order by transfers whatever asset was asked
// for: the list in the summary is the same for every one of them.
func TestRequestedAssetKeepsTheListOrder(t *testing.T) {
	all := manyTronAssets(t, 30)
	// Ties on both sides of a requested asset: the contract breaks them.
	for i := 8; i < 13; i++ {
		all[i]["n_in"] = all[8]["n_in"]
	}
	all = append(all, trxAssetRow("1000000", "0", 21, 0), trc10AssetRow("1002000", 12))
	var want []string
	{
		out, src, _, err := runTronAssets(t, all, "")
		if err != nil {
			t.Fatalf("Invoke: %v", err)
		}
		if src.orders[0] != "n_in + n_out DESC, Contract, AssetId" {
			t.Errorf("no asset was asked for and the order is %q", src.orders[0])
		}
		want = summaryAssets(out)
	}
	asked := []string{"TRX", "1002000"}
	for _, r := range all[:30] {
		asked = append(asked, r["Contract"].(string))
	}
	for _, a := range asked {
		out, _, _, err := runTronAssets(t, all, a)
		if err != nil {
			t.Fatalf("asset %s: %v", a, err)
		}
		if got := summaryAssets(out); !slices.Equal(got, want) {
			t.Errorf("asset %s: summary.assets = %v, want %v", a, got, want)
		}
	}
}

// An address that truly has no transfers of the asset is still told so: in a
// report that names the asset (an error until BIT-16383).
func TestRequestedAssetWithoutTransfers(t *testing.T) {
	req := synth(t, "Req", 9)
	check := func(name string, out map[string]any, err error, balance any) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: Invoke: %v", name, err)
		}
		p := out["params"].(map[string]any)
		if p["no_transfers_in_window"] != true || !strings.Contains(noteWith(notesOf(out), "no transfers of"), req) {
			t.Errorf("%s: params %v", name, p)
		}
		if s := out["summary"].(map[string]any); s["balance"] != balance || s["asset"].(map[string]any)["asset"] != req {
			t.Errorf("%s: summary balance %v, asset %v", name, s["balance"], s["asset"])
		}
	}
	out, _, _, err := runTronAssets(t, manyTronAssets(t, 250), req)
	check("never moved", out, err, "0")
	// Transfers only outside the window: the row is there for the balance.
	r := usdtAssetRow("0", "0", 0, 0)
	r["Contract"] = req
	r["Received_All"] = "5000000"
	out, _, _, err = runTronAssets(t, append(manyTronAssets(t, 250), r), req)
	check("out of the window", out, err, "5.000000")
}

// With no asset asked for, the statements are what they were; and a value that
// is not of the asset's form never reaches one.
func TestAssetsOrderWithoutARequestedAsset(t *testing.T) {
	if s := assetsStatement(at5Target, window{}, tronAsset{}, 1, 1); !strings.Contains(s, "\nORDER BY n_in + n_out DESC, Contract, AssetId\nLIMIT 200\n") {
		t.Errorf("tron:\n%s", s)
	}
	if s := ethAssetsStatement(ethTarget, window{}, tronAsset{}, 1, 1); !strings.Contains(s, "\nORDER BY n_in + n_out DESC, Contract\nLIMIT 200\n") {
		t.Errorf("ethereum:\n%s", s)
	}
	bad := tronAsset{Key: "x", Contract: "x') DESC; --", TRC10: "1' OR 1"}
	if tr, et := bad.firstTerm(), ethFirstTerm(bad); tr != "" || et != "" {
		t.Errorf("an unchecked value reached the order: %q, %q", tr, et)
	}
}
