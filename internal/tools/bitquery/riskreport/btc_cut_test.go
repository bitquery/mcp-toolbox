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
)

// btcMany is a chain of n receipts and m spends of 0.001 BTC each, whose windowed
// totals are the given ones. from names the sender of the i-th receipt.
func btcMany(n, m int, recvTotal, sentTotal string, from func(i int) string) *fakeBtcChain {
	const t = "2026-09-01 00:00:00"
	f := &fakeBtcChain{price: "200000",
		addrXfers: btcXfersRowM(recvTotal, sentTotal, t, t, t, t),
		recvAgg:   btcAggRowM(recvTotal, recvTotal, n, t, t, t, t),
		spendAgg:  btcAggRowM(sentTotal, sentTotal, m, t, t, t, t),
		inputs:    map[btcTxKey][]map[string]any{}, outputs: map[btcTxKey][]map[string]any{}}
	for i := range n {
		b := uint64(1000 + i)
		f.recvTx = append(f.recvTx, btcTxRowM(b, 1, "0.00100000", 1, t, fmt.Sprintf("aa%06d", i)))
		f.inputs[btcTxKey{Block: b, TxIndex: 1}] = []map[string]any{btcPartRowM(b, 1, from(i), "0.00100000", "0.00100000", "")}
	}
	for i := range m {
		b := uint64(5000 + i)
		f.spendTx = append(f.spendTx, btcTxRowM(b, 2, "0.00100000", 1, t, ""))
		f.outputs[btcTxKey{Block: b, TxIndex: 2}] = []map[string]any{btcPartRowM(b, 2, btcSanc, "0.00100000", "0.00100000", fmt.Sprintf("bb%06d", i))}
	}
	return f
}

// A Bitcoin report reads the largest transactions of a side, and said of the rest
// "1 counterparty, 0.00000000, counted as unattributed": a placeholder, and not
// true. What was not read is a cut of its own, with no count, and with its amount
// where that is known.
func TestBitcoinTransactionCut(t *testing.T) {
	plain := func(int) string { return btcPlain }
	windowed, whole := map[string]any{"before_time": "2026-09-10"}, map[string]any{}
	refused := func(f *fakeBtcChain, k btcTxKey) *fakeBtcChain {
		f.errKey, f.errKeyErr = &k, btcLimitErr(396, "TOO_MANY_ROWS_OR_BYTES")
		return f
	}
	args := func(p map[string]any) map[string]any {
		a := map[string]any{"chain": "bitcoin", "address": btcTarget}
		for k, v := range p {
			a[k] = v
		}
		return a
	}
	for _, c := range []struct {
		name  string
		chain func() *fakeBtcChain
		p     map[string]any
		limit int
		cuts  []string // reason direction counterparties amount
		md    []string
	}{
		{"nothing cut", func() *fakeBtcChain { return btcMany(3, 2, "0.00300000", "0.00200000", plain) }, whole, 0, nil, nil},
		{"one under the cap", func() *fakeBtcChain { return btcMany(btcExpandTxCap-1, 0, "0.99900000", "0.00000000", plain) }, windowed, 0, nil, nil},
		{"the list is cut, the total is of the same read", func() *fakeBtcChain { return btcMany(btcExpandTxCap, 2, "1.50000000", "0.00200000", plain) }, windowed, 0,
			[]string{"transaction_limit received - 0.50000000"}, []string{"- transaction_limit received: 0.50000000 BTC\n"}},
		{"the same on the other side", func() *fakeBtcChain { return btcMany(2, btcExpandTxCap, "0.00200000", "1.25000000", plain) }, windowed, 0,
			[]string{"transaction_limit sent - 0.25000000"}, []string{"- transaction_limit sent: 0.25000000 BTC\n"}},
		{"the list is cut, the total is of another table", func() *fakeBtcChain { return btcMany(btcExpandTxCap, 2, "1.50000000", "0.00200000", plain) }, whole, 0,
			[]string{"transaction_limit received - -"}, []string{"- transaction_limit received: amount not known\n"}},
		{"a total below what was listed", func() *fakeBtcChain { return btcMany(btcExpandTxCap, 2, "0.90000000", "0.00200000", plain) }, windowed, 0,
			[]string{"transaction_limit received - -"}, []string{"- transaction_limit received: amount not known\n"}},
		{"a read refused half way", func() *fakeBtcChain {
			return refused(btcMany(2*btcPartsChunk+100, 2, "0.70000000", "0.00200000", plain), btcTxKey{Block: uint64(1000 + 2*btcPartsChunk + 50), TxIndex: 1})
		}, whole, 0, []string{"transaction_limit received - 0.10000000"}, []string{"- transaction_limit received: 0.10000000 BTC\n"}},
		{"both", func() *fakeBtcChain {
			return refused(btcMany(btcExpandTxCap, 2, "1.50000000", "0.00200000", plain), btcTxKey{Block: uint64(1000 + 3*btcPartsChunk), TxIndex: 1})
		}, windowed, 0, []string{"transaction_limit received - 0.60000000"}, nil},
		{"with more counterparties than are kept", func() *fakeBtcChain {
			return btcMany(btcExpandTxCap, 2, "1.50000000", "0.00200000", func(i int) string { return []string{btcPlain, btcPlain, btcExch}[i%3] })
		}, windowed, 1, []string{"counterparty_limit received 1 0.33300000", "transaction_limit received - 0.50000000"},
			[]string{"- counterparty_limit received: 0.33300000 BTC\n", "- transaction_limit received: 0.50000000 BTC\n"}},
	} {
		chain := c.chain()
		o := decode(t, invokeReport(t, newBtcLimited(t, chain, c.limit), chain, args(c.p)))
		var got []string
		for _, x := range o["params"].(map[string]any)["cuts"].([]any) {
			m := x.(map[string]any)
			show := func(k string) string {
				if v, ok := m[k]; ok {
					return fmt.Sprint(v)
				}
				return "-"
			}
			got = append(got, fmt.Sprintf("%v %v %s %s", m["reason"], m["direction"], show("counterparties"), show("amount")))
			if note := m["note"].(string); m["reason"] == "transaction_limit" && (strings.Contains(note, "counted as unattributed") || !strings.Contains(note, "in no connection and not in unattributed")) {
				t.Errorf("%s: note %q", c.name, note)
			}
		}
		if !slices.Equal(got, c.cuts) {
			t.Errorf("%s: cuts %q, want %q", c.name, got, c.cuts)
		}
		cut := len(c.cuts) > 0
		if p, h := completeOf(o); p != !cut || h != !cut {
			t.Errorf("%s: complete %v, at_a_glance %v", c.name, p, h)
		}
		notes := fmt.Sprint(o["params"].(map[string]any)["notes"])
		if strings.Contains(notes, "pass_through is measured on the counterparties returned") != cut || strings.Contains(notes, "only the largest were analysed") != cut {
			t.Errorf("%s: notes %s", c.name, notes)
		}
		chain = c.chain()
		md := textOf(t, newBtcLimited(t, chain, c.limit), chain, args(c.p), "markdown")
		for _, want := range c.md {
			if !strings.Contains(md, want) {
				t.Errorf("%s: markdown\n%s\nwant %q", c.name, md, want)
			}
		}
		if strings.Contains(md, "## Cuts") != cut {
			t.Errorf("%s: markdown\n%s", c.name, md)
		}
	}

	// A cut that counts nothing still says 0 where it always did.
	chain := &fakeChain{assets: []map[string]any{usdtAssetRow("1000000000", "0", 1, 0)},
		edges: []map[string]any{edgeRow("in", plainSender, "1000000000", "1000000000", "1000000000", 1, [4]string{"1", "1", "1000000000", "1000000000"}, "aa")}}
	o := decode(t, invokeReport(t, newTestTool(t, chain, &fakeLabels{}), chain, map[string]any{"chain": "tron", "address": at5Target, "view": "all"}))
	zero := 0
	for _, x := range o["params"].(map[string]any)["cuts"].([]any) {
		v, ok := x.(map[string]any)["counterparties"]
		if !ok {
			t.Errorf("a cut without a count: %v", x)
		}
		if v == float64(0) {
			zero++
		}
	}
	if zero == 0 {
		t.Error("the fixture has no cut of 0 counterparties")
	}
}

func newBtcLimited(t *testing.T, chain *fakeBtcChain, limit int) Tool {
	t.Helper()
	tool := newBtcTestTool(t, chain, &fakeLabels{})
	if limit > 0 {
		tool.m.th.CounterpartyLimit = limit
	}
	return tool
}
