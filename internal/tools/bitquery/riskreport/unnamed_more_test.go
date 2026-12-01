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
	"math/big"
	"testing"
)

// unnamedMap keys rows as the search does: direction, address, cut.
func unnamedMap(rows ...unnamedOut) map[string]*unnamedOut {
	m := map[string]*unnamedOut{}
	for i := range rows {
		r := rows[i]
		d := received
		if r.sentRaw.Sign() > 0 {
			d = sent
		}
		m[d.String()+"\x00"+r.Address+"\x00"+r.Cut] = &r
	}
	return m
}

func unnamedRow(addr, cut string, recv, sent int64) unnamedOut {
	return unnamedOut{Address: addr, Cut: cut, recvRaw: big.NewInt(recv), sentRaw: big.NewInt(sent), EvidencePath: []string{}}
}

// unnamed_more.addresses counts addresses. In view all an address has a row per
// direction and cut, and each used to count as one more address.
func TestUnnamedMoreCountsAddresses(t *testing.T) {
	rows := unnamedMap(
		unnamedRow("A", "hub", 100, 0),
		unnamedRow("B", "history_incomplete", 50, 0), // two cuts of one direction
		unnamedRow("B", "unspent", 40, 0),
		unnamedRow("C", "max_hops", 30, 0), // one cut in both directions
		unnamedRow("C", "max_hops", 0, 20),
		unnamedRow("D", "max_hops", 10, 0),
		unnamedRow("A", "budget", 5, 0), // listed above, and a row in the rest
	)
	for _, c := range []struct {
		limit, listed, addresses int
		recv, sent               string
	}{
		{1, 1, 4, "135", "20"}, // B, C, D and the second row of A
		{2, 2, 4, "85", "20"},  // B has one row listed and one in the rest
		{3, 3, 3, "45", "20"},  // C, D and A
		{6, 6, 1, "5", "0"},
	} {
		got, more := unnamedRows(rows, c.limit, 0)
		if len(got) != c.listed || more == nil {
			t.Fatalf("limit %d: %d rows listed, more %v", c.limit, len(got), more)
		}
		if more.Addresses != c.addresses {
			t.Errorf("limit %d: unnamed_more.addresses = %d, want %d distinct addresses", c.limit, more.Addresses, c.addresses)
		}
		// Only the count is by address; the amounts still sum every row.
		if more.Received != c.recv || more.Sent != c.sent {
			t.Errorf("limit %d: received %s, sent %s, want %s, %s", c.limit, more.Received, more.Sent, c.recv, c.sent)
		}
	}
	if got, more := unnamedRows(rows, 7, 0); len(got) != 7 || more != nil {
		t.Errorf("limit 7: %d rows, more %v", len(got), more)
	}
}

// The same on a whole report: an unlabelled counterparty on both sides of the
// target, cut at the last hop, is one address with two rows.
func TestUnnamedMoreOnAReport(t *testing.T) {
	const both = at5Xinbi
	in, outTot := [4]string{"2", "2", "4000000000", "4000000000"}, [4]string{"1", "1", "500000000", "500000000"}
	chain := &fakeChain{
		assets: []map[string]any{usdtAssetRow("4000000000", "500000000", 2, 1)},
		edges: []map[string]any{
			edgeRow("in", plainSender, "3000000000", "3000000000", "3000000000", 1, in, "aa"),
			edgeRow("in", both, "1000000000", "1000000000", "1000000000", 1, in, "bb"),
			edgeRow("out", both, "500000000", "500000000", "500000000", 1, outTot, "cc"),
		},
	}
	tool := newTestToolWith(t, chain, &fakeLabels{}, func(mc *MethodConfig) { mc.Thresholds.UnnamedLimit = 1 })
	res, err := tool.Invoke(context.Background(), chain, mustParams(t, tool, map[string]any{"chain": "tron", "address": at5Target, "view": "all", "max_hops": 1}), "")
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	out := decode(t, res)
	if un := out["unnamed_connections"].([]any); len(un) != 1 || un[0].(map[string]any)["address"] != plainSender {
		t.Fatalf("unnamed_connections = %v", un)
	}
	more := out["unnamed_more"].(map[string]any)
	if more["addresses"] != float64(1) || more["received"] != "1000.000000" || more["sent"] != "500.000000" {
		t.Errorf("unnamed_more = %v, want 1 address with both amounts", more)
	}
}
