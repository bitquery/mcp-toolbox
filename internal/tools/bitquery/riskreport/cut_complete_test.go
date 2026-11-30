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

// hasCut is whether a report lists a counterparty_limit cut.
func hasCut(out map[string]any) bool {
	for _, c := range out["params"].(map[string]any)["cuts"].([]any) {
		if c.(map[string]any)["reason"] == "counterparty_limit" {
			return true
		}
	}
	return false
}

func completeOf(out map[string]any) (params, head any) {
	return out["params"].(map[string]any)["complete"], out["at_a_glance"].(map[string]any)["complete"]
}

// A direct report whose counterparties were cut at counterparty_limit is not
// complete: the ones past it were not looked up, neither for an entity nor for
// a flag. It holds on every chain, as it does in view all and for a Bitcoin
// report cut at its transaction list.
func TestCounterpartyLimitCutIsNotComplete(t *testing.T) {
	t.Run("tron", func(t *testing.T) {
		for _, total := range []string{"1", "3"} {
			newChain := func() *fakeChain {
				return &fakeChain{
					assets: []map[string]any{usdtAssetRow("3000000000", "0", 3, 0)},
					edges: []map[string]any{edgeRow("in", plainSender, "1000000000", "1000000000", "1000000000", 1,
						[4]string{total, total, "3000000000", "3000000000"}, "aa")},
				}
			}
			cut := total != "1"
			tool := newTestTool(t, newChain(), &fakeLabels{})
			res, err := tool.Invoke(context.Background(), newChain(), mustParams(t, tool, map[string]any{"chain": "tron", "address": at5Target}), "")
			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}
			out := decode(t, res)
			if hasCut(out) != cut {
				t.Fatalf("%s counterparties: cut listed = %v", total, hasCut(out))
			}
			if p, h := completeOf(out); p != !cut || h != !cut {
				t.Errorf("%s counterparties, 1 listed: complete = %v, at_a_glance %v, want %v", total, p, h, !cut)
			}
			res, err = tool.Invoke(context.Background(), newChain(), mustParams(t, tool, map[string]any{"chain": "tron", "address": at5Target, "format": "markdown"}), "")
			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}
			items, _ := tools.SplitResult(res)
			if md := items[0].(tools.TextResult).Text; strings.Contains(md, "complete: true") == cut {
				t.Errorf("%s counterparties, 1 listed:\n%s", total, md)
			}
		}
	})
	t.Run("ethereum", func(t *testing.T) {
		eth := &fakeEthChain{price: "2500", assets: []map[string]any{ethNativeAssetRow("3000000000000000000", "0", 3, 0)},
			edges: []map[string]any{edgeRow("in", ethPlain, oneETH, oneETH, oneETH, 1, [4]string{"3", "3", "3000000000000000000", "3000000000000000000"}, "aa")}}
		out := ethInvoke(t, eth, map[string]any{"asset": "ETH"})
		if p, h := completeOf(out); !hasCut(out) || p != false || h != false {
			t.Errorf("cut %v, complete = %v, at_a_glance %v", hasCut(out), p, h)
		}
	})
	// Bitcoin found every transaction and more counterparties than the limit:
	// nothing was truncated upstream, only the list of counterparties.
	t.Run("bitcoin", func(t *testing.T) {
		for _, limit := range []int{0, 1} {
			btc := btcSampleChain()
			tool := newBtcTestTool(t, btc, btcSampleLabels())
			if limit > 0 {
				tool.m.th.CounterpartyLimit = limit
			}
			res, err := tool.Invoke(context.Background(), btc, mustParams(t, tool, map[string]any{"chain": "bitcoin", "address": btcTarget}), "")
			if err != nil {
				t.Fatalf("Invoke: %v", err)
			}
			out := decode(t, res)
			cut := limit > 0
			if hasCut(out) != cut {
				t.Fatalf("limit %d: cut listed = %v", limit, hasCut(out))
			}
			if p, h := completeOf(out); p != !cut || h != !cut {
				t.Errorf("limit %d: complete = %v, at_a_glance %v, want %v", limit, p, h, !cut)
			}
		}
	})
}
