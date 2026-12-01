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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/googleapis/mcp-toolbox/internal/log"
	"github.com/googleapis/mcp-toolbox/internal/server"
	"github.com/googleapis/mcp-toolbox/internal/sources"
	"github.com/googleapis/mcp-toolbox/internal/testutils"
	"github.com/googleapis/mcp-toolbox/internal/tools"
	"github.com/googleapis/mcp-toolbox/internal/util"
)

// ofacSeven are the seven addresses of OFAC's TRX list that carried no ofac
// label row on 2026-10-16. The entity names, the list dates and the designation
// dates in this file are made up.
var ofacSeven = []string{
	"TBEmt7kPSwAv6NJTYKNdBVW524bUfPwJpJ",
	"TCUmMCHQEbFFdGvfdg2LeS64QfzUKP2AgW",
	"TCifMAMwst3oEJx8GaNfqZw75dkFUa8vjG",
	"TDxZ1XTZCmqkJJW2eJT362z6omRchJyGBX",
	"THwbVuBBb26abe5TrAsYUpYz9mhWnBppdz",
	"TJjRAn9kLiyh8h6gjBjaYjkfDkskgZfyW9",
	"TWJmTGhquvdp1jhBmgeGxBBwefteGZUQYW",
}

// vendorRows are the label rows such an address carries instead: an issuer
// block (Illegal Service), and a vendor's values the label map keeps as
// evidence or as an exchange's deposit address.
func vendorRows() []map[string]any {
	return []map[string]any{
		{"label_type": "cex-deposit-address", "label_value": "binance-deposit", "source": srcSweep, "recorded_at": "2026-01-01 00:00:00"},
		{"label_type": "issuer-blocked-usdt", "label_value": "banned-by-usdt", "source": srcIssuerBan, "recorded_at": "2026-01-01 00:00:00"},
		{"label_type": "risk-flag", "label_value": "risk-flag-binance", "source": "vendor-x", "recorded_at": "2026-01-01 00:00:00"},
		{"label_type": "sanctioned-entity", "label_value": "sanctioned-entity-binance", "source": "vendor-x", "recorded_at": "2026-01-01 00:00:00"},
	}
}

func writeLists(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sanctions_lists.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func withLists(path string) func(*MethodConfig) {
	return func(mc *MethodConfig) { mc.SanctionsLists = &SanctionsListsConfig{File: path} }
}

// listJSON is one list of a data file; a row is a JSON object.
func listJSON(name, asOf string, rows ...string) string {
	return fmt.Sprintf(`{"name": %q, "as_of": %q, "addresses": [%s]}`, name, asOf, strings.Join(rows, ",\n"))
}

func fileJSON(lists ...string) string { return `{"lists": [` + strings.Join(lists, ",\n") + `]}` }

func rowJSON(chain, addr, entity, designated string) string {
	s := fmt.Sprintf(`{"chain": %q, "address": %q`, chain, addr)
	if entity != "" {
		s += fmt.Sprintf(`, "entity": %q`, entity)
	}
	if designated != "" {
		s += fmt.Sprintf(`, "designated_on": %q`, designated)
	}
	return s + "}"
}

func sevenFile(t *testing.T) string {
	t.Helper()
	var rows []string
	for _, a := range ofacSeven {
		rows = append(rows, rowJSON("tron", a, "EXAMPLE PARTY", "2026-09-01"))
	}
	return writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rows...)))
}

// contactChain is a wallet that received 4,000 USDT in two transfers from cp,
// 2026-08-30 10:36:03 to 2026-09-08 08:00:03 (edgeRow's times), and nothing else.
func contactChain(cp string) *fakeChain {
	return &fakeChain{
		assets: []map[string]any{usdtAssetRow("4000000000", "0", 2, 0)},
		edges: []map[string]any{edgeRow("in", cp, "4000000000", "4000000000", "3000000000", 2,
			[4]string{"1", "2", "4000000000", "4000000000"}, "aa", "bb")},
	}
}

func invokeReport(t *testing.T, tool Tool, src sources.Source, p map[string]any) any {
	t.Helper()
	res, err := tool.Invoke(context.Background(), src, mustParams(t, tool, p), "")
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	return res
}

func textOf(t *testing.T, tool Tool, src sources.Source, p map[string]any, format string) string {
	t.Helper()
	p["format"] = format
	items, _ := tools.SplitResult(invokeReport(t, tool, src, p))
	return items[0].(tools.TextResult).Text
}

func markdownOf(t *testing.T, tool Tool, src sources.Source, p map[string]any) string {
	t.Helper()
	return textOf(t, tool, src, p, "markdown")
}

func flagsOf(out map[string]any, typ string) []map[string]any {
	var fs []map[string]any
	for _, f := range out["flags"].([]any) {
		if fm := f.(map[string]any); fm["type"] == typ {
			fs = append(fs, fm)
		}
	}
	return fs
}

// listsIn are the list entries of a flag.
func listsIn(f map[string]any) []map[string]any {
	var out []map[string]any
	ls, _ := f["detail"].(map[string]any)["sanctions_lists"].([]any)
	for _, l := range ls {
		out = append(out, l.(map[string]any))
	}
	return out
}

// TestSanctionsListSevenAddresses: each of the seven raises direct_sanctions
// with the list named, whatever its labels, in both views; without the key it
// does not (the defect of 2026-10-16).
func TestSanctionsListSevenAddresses(t *testing.T) {
	path := sevenFile(t)
	for _, addr := range ofacSeven {
		for name, rows := range map[string][]map[string]any{"no label row": nil, "the vendor's rows": vendorRows()} {
			for _, view := range []string{"direct", "all"} {
				run := func(change func(*MethodConfig)) map[string]any {
					chain := contactChain(addr)
					tool := newTestToolWith(t, chain, &fakeLabels{rows: map[string][]map[string]any{addr: rows}}, change)
					return decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target, "view": view}))
				}
				off, on := run(nil), run(withLists(path))
				if n := len(flagsOf(off, "direct_sanctions")); n != 0 {
					t.Fatalf("%s, %s, %s: %d direct_sanctions flags without the key, want none", addr, name, view, n)
				}
				fs := flagsOf(on, "direct_sanctions")
				if len(fs) != 1 {
					t.Errorf("%s, %s, %s: %d direct_sanctions flags, want 1: %v", addr, name, view, len(fs), on["flags"])
					continue
				}
				d := fs[0]["detail"].(map[string]any)
				for k, want := range map[string]any{"counterparty": addr, "direction": "received", "entity": "EXAMPLE PARTY", "entity_type": "Sanctions",
					"list_source": "OFAC SDN", "amount": "4000.000000", "transfers": float64(2), "first": "2026-08-30 10:36:03", "last": "2026-09-08 08:00:03"} {
					if d[k] != want {
						t.Errorf("%s, %s, %s: detail.%s = %v, want %v", addr, name, view, k, d[k], want)
					}
				}
				if fmt.Sprint(fs[0]["evidence_txs"]) != "[aa bb]" {
					t.Errorf("%s: evidence_txs = %v", addr, fs[0]["evidence_txs"])
				}
				if d["label_source"] != "OFAC SDN" || d["label_source_class"] != "sanctions-list" || d["label_value"] != "EXAMPLE PARTY" || d["label_recorded_at"] != "" {
					t.Errorf("%s: the flag does not give the list as its source: %v", addr, d)
				}
				if ls := listsIn(fs[0]); len(ls) != 1 || ls[0]["list"] != "OFAC SDN" || ls[0]["as_of"] != "2026-10-16" || ls[0]["entity"] != "EXAMPLE PARTY" || ls[0]["designated_on"] != "2026-09-01" {
					t.Errorf("%s: sanctions_lists = %v", addr, ls)
				}
				if st := on["params"].(map[string]any)["flags_status"].(map[string]any)["direct_sanctions"]; st != "found" {
					t.Errorf("%s: flags_status.direct_sanctions = %v", addr, st)
				}
				// The match counts as a sanctions label: it sets the score and the
				// connection, above what the vendor's rows say.
				if sc := on["score"].(map[string]any); sc["value"] != float64(100) || sc["direct_floor"] != float64(100) ||
					sc["direct_floor_from"].(map[string]any)["entity_type"] != "Sanctions" {
					t.Errorf("%s, %s, %s: score %v, want 100 with the floor from Sanctions", addr, name, view, sc)
				}
				conns := on["connections"].([]any)
				if len(conns) != 1 {
					t.Errorf("%s, %s, %s: connections %v, want one", addr, name, view, conns)
					continue
				}
				c := conns[0].(map[string]any)
				if c["entity"] != "EXAMPLE PARTY" || c["entity_type"] != "Sanctions" || c["label_source"] != "OFAC SDN" || c["label_source_class"] != "sanctions-list" || c["received"] != "4000.000000" {
					t.Errorf("%s, %s, %s: connection %v", addr, name, view, c)
				}
				if ot := fmt.Sprint(c["other_types"]); (rows != nil) != strings.Contains(ot, "Illegal Service") {
					t.Errorf("%s, %s, %s: other_types %v", addr, name, view, ot)
				}
			}
		}
	}
}

// stamp blanks the values that differ between two runs of one report.
func stamp(s string) string {
	s = regexp.MustCompile(`2[0-9]{3}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z`).ReplaceAllString(s, "T")
	return regexp.MustCompile(`"(timing_ms|ms)":[0-9]+`).ReplaceAllString(s, `"$1":0`)
}

func rawReport(t *testing.T, change func(*MethodConfig), format string) string {
	t.Helper()
	chain := contactChain(at5Xinbi)
	labels := &fakeLabels{rows: map[string][]map[string]any{at5Xinbi: {
		{"label_type": "sanctioned-entity", "label_value": "sanctioned-xinbi-guarantee", "source": "ofac", "recorded_at": "2026-09-16 00:00:00"}}}}
	tool := newTestToolWith(t, chain, labels, change)
	p := map[string]any{"chain": "tron", "address": at5Target, "format": format}
	if format != "json" {
		return stamp(textOf(t, tool, chain, p, format))
	}
	b, err := json.Marshal(invokeReport(t, tool, chain, p))
	if err != nil {
		t.Fatal(err)
	}
	return stamp(string(b))
}

// TestSanctionsListWithoutMatch: without the key a report holds no trace of
// the lists; with it and no match, only params.sanctions_lists and one note are
// added.
func TestSanctionsListWithoutMatch(t *testing.T) {
	off := rawReport(t, nil, "json")
	if strings.Contains(off, "sanctions_lists") || strings.Contains(off, "list_source") || strings.Contains(off, "sanctions list") {
		t.Errorf("a report without the key names the lists: %s", off)
	}
	on := rawReport(t, withLists(sevenFile(t)), "json")
	var a, b map[string]any
	if err := json.Unmarshal([]byte(off), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(on), &b); err != nil {
		t.Fatal(err)
	}
	p := b["params"].(map[string]any)
	if p["sanctions_lists"] == nil {
		t.Fatalf("params.sanctions_lists is missing: %v", p)
	}
	delete(p, "sanctions_lists")
	var notes []any
	for _, n := range p["notes"].([]any) {
		if !strings.Contains(n.(string), "OFAC SDN") {
			notes = append(notes, n)
		}
	}
	if len(notes) != len(p["notes"].([]any))-1 {
		t.Errorf("notes = %v, want one that names the list", p["notes"])
	}
	p["notes"] = notes
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	if !bytes.Equal(x, y) {
		t.Errorf("a report without a match differs beyond params.sanctions_lists and its note:\n off %s\n on  %s", x, y)
	}
	for _, format := range []string{"markdown", "csv"} {
		if doc := rawReport(t, nil, format); strings.Contains(doc, "list as of") || strings.Contains(doc, "OFAC SDN") {
			t.Errorf("%s without the key names the lists:\n%s", format, doc)
		}
	}
}

// TestSanctionsListAndLabelOneFlag: a sanctions label and a list on one
// address give one flag per direction, with the label's fields as they are
// today and the list beside them.
func TestSanctionsListAndLabelOneFlag(t *testing.T) {
	addr := ofacSeven[0]
	run := func(change func(*MethodConfig)) map[string]any {
		chain := &fakeChain{
			assets: []map[string]any{usdtAssetRow("4000000000", "3000000000", 1, 1)},
			edges: []map[string]any{
				edgeRow("in", addr, "4000000000", "4000000000", "4000000000", 1, [4]string{"1", "1", "4000000000", "4000000000"}, "aa"),
				edgeRow("out", addr, "3000000000", "3000000000", "3000000000", 1, [4]string{"1", "1", "3000000000", "3000000000"}, "bb"),
			},
		}
		labels := &fakeLabels{rows: map[string][]map[string]any{addr: {
			{"label_type": "sanctioned-entity", "label_value": "sanctioned-by-ofac-example-party", "source": "ofac", "recorded_at": "2026-09-16 00:00:00"}}}}
		tool := newTestToolWith(t, chain, labels, change)
		return decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))
	}
	off, on := run(nil), run(withLists(sevenFile(t)))
	a, b := flagsOf(off, "direct_sanctions"), flagsOf(on, "direct_sanctions")
	if len(a) != 2 || len(b) != 2 {
		t.Fatalf("direct_sanctions flags: %d without the list, %d with it, want 2 and 2", len(a), len(b))
	}
	if fmt.Sprint(off["score"]) != fmt.Sprint(on["score"]) {
		t.Errorf("the score changed:\n off %v\n on  %v", off["score"], on["score"])
	}
	// One connection, with the label's entity and amounts; the list is one
	// source more.
	ca, cb := off["connections"].([]any), on["connections"].([]any)
	if len(ca) != 1 || len(cb) != 1 {
		t.Fatalf("connections: %v, %v", ca, cb)
	}
	conn := cb[0].(map[string]any)
	if fmt.Sprint(conn["other_sources"]) != "[OFAC SDN]" {
		t.Errorf("other_sources = %v, want the list", conn["other_sources"])
	}
	delete(conn, "other_sources")
	if fmt.Sprint(ca) != fmt.Sprint(cb) {
		t.Errorf("the connection changed:\n off %v\n on  %v", ca, cb)
	}
	for i := range a {
		da, db := a[i]["detail"].(map[string]any), b[i]["detail"].(map[string]any)
		for k, v := range da {
			if fmt.Sprint(db[k]) != fmt.Sprint(v) {
				t.Errorf("detail.%s = %v, without the list %v", k, db[k], v)
			}
		}
		if len(db) != len(da)+2 {
			t.Errorf("detail keys: %d, want the label's %d and 2 more: %v", len(db), len(da), db)
		}
		if ls := listsIn(b[i]); len(ls) != 1 || ls[0]["list"] != "OFAC SDN" || db["list_source"] != "OFAC SDN" || db["label_source"] != "ofac" {
			t.Errorf("flag %d: %v", i, db)
		}
	}
}

// TestSanctionsListTwoLists: an address on two lists raises one flag that
// names both; two lists are not a conflict.
func TestSanctionsListTwoLists(t *testing.T) {
	addr := ofacSeven[0]
	path := writeLists(t, fileJSON(
		listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", addr, "EXAMPLE PARTY", "2026-09-01")),
		listJSON("UK OFSI", "2026-10-15", rowJSON("tron", addr, "Example Company Limited", "")),
	))
	chain := contactChain(addr)
	tool := newTestToolWith(t, chain, &fakeLabels{}, withLists(path))
	out := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))
	fs := flagsOf(out, "direct_sanctions")
	if len(fs) != 1 {
		t.Fatalf("%d flags, want 1: %v", len(fs), fs)
	}
	d := fs[0]["detail"].(map[string]any)
	if d["list_source"] != "OFAC SDN, UK OFSI" || d["entity"] != "EXAMPLE PARTY" {
		t.Errorf("detail: %v", d)
	}
	if c := connByType(out, "Sanctions"); c == nil || c["label_source"] != "OFAC SDN, UK OFSI" || c["entity"] != "EXAMPLE PARTY" || c["other_sources"] != nil {
		t.Errorf("connection: %v", c)
	}
	ls := listsIn(fs[0])
	if len(ls) != 2 || ls[1]["list"] != "UK OFSI" || ls[1]["entity"] != "Example Company Limited" || ls[1]["designated_on"] != nil || ls[1]["transfers_vs_designation"] != nil {
		t.Errorf("sanctions_lists: %v", ls)
	}
}

// TestSanctionsListDesignation: the designation date is printed beside the
// transfer times, and a transfer made before it is listed but never called a
// breach. The transfers run from 2026-08-30 to 2026-09-08.
func TestSanctionsListDesignation(t *testing.T) {
	addr := ofacSeven[1]
	for _, c := range []struct{ designated, want string }{
		{"2026-09-16", "before"},      // every transfer earlier
		{"2026-09-09", "before"},      // the day after the last one
		{"2026-09-08", "spans"},       // the day of the last one
		{"2026-09-01", "spans"},       // in between
		{"2026-08-31", "spans"},       // the day after the first one
		{"2026-08-30", "on_or_after"}, // the day of the first one
		{"2026-01-01", "on_or_after"}, // every transfer later
		{"", ""},                      // the file has no date
	} {
		path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", addr, "EXAMPLE PARTY", c.designated))))
		chain := contactChain(addr)
		tool := newTestToolWith(t, chain, &fakeLabels{}, withLists(path))
		res := invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target})
		fs := flagsOf(decode(t, res), "direct_sanctions")
		if len(fs) != 1 {
			t.Errorf("designated %q: %d flags, want 1 (listed whatever the date)", c.designated, len(fs))
			continue
		}
		ls := listsIn(fs[0])
		if len(ls) != 1 {
			t.Errorf("designated %q: lists %v", c.designated, ls)
			continue
		}
		got, _ := ls[0]["transfers_vs_designation"].(string)
		date, _ := ls[0]["designated_on"].(string)
		if got != c.want || date != c.designated {
			t.Errorf("designated %q: transfers_vs_designation %q (want %q), designated_on %q", c.designated, got, c.want, date)
		}
		raw, _ := json.Marshal(res)
		md := markdownOf(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target})
		for _, text := range []string{string(raw), md} {
			if low := strings.ToLower(text); strings.Contains(low, "breach") || strings.Contains(low, "violat") {
				t.Errorf("designated %q: the report calls a contact a breach: %s", c.designated, text)
			}
		}
		// The times and the date stand on one line.
		var line string
		for _, l := range strings.Split(md, "\n") {
			if strings.Contains(l, addr) && strings.Contains(l, "OFAC SDN") {
				line = l
			}
		}
		if !strings.Contains(line, "2026-08-30 10:36:03") || !strings.Contains(line, "2026-09-08 08:00:03") {
			t.Errorf("designated %q: the markdown line has no transfer times: %q", c.designated, line)
		}
		if c.designated != "" && !strings.Contains(line, "designated "+c.designated) {
			t.Errorf("the markdown line has no designation date %s: %q", c.designated, line)
		}
	}
}

// TestSanctionsListTimingWithoutTimes: a counterparty without transfer times
// gets the date and no comparison.
func TestSanctionsListTimingWithoutTimes(t *testing.T) {
	for _, c := range [][3]string{{"", "", ""}, {"2026-08-30 10:36:03", "", ""}, {"", "2026-09-08 08:00:03", ""}, {"2026-08-30 10:36:03", "2026-09-08 08:00:03", "spans"}} {
		if got := designationTiming(c[0], c[1], "2026-09-01"); got != c[2] {
			t.Errorf("designationTiming(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

// TestSanctionsListTimingPerFlag: each flag carries the timing of its own
// transfers, within a report and from one report to the next.
func TestSanctionsListTimingPerFlag(t *testing.T) {
	addr := ofacSeven[4]
	path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", addr, "EXAMPLE PARTY", "2026-08-01"))))
	in := edgeRow("in", addr, "4000000000", "4000000000", "4000000000", 1, [4]string{"1", "1", "4000000000", "4000000000"}, "aa")
	in["First"], in["Last"] = "2026-07-01 00:00:00", "2026-07-02 00:00:00"
	out := edgeRow("out", addr, "3000000000", "3000000000", "3000000000", 1, [4]string{"1", "1", "3000000000", "3000000000"}, "bb")
	chain := &fakeChain{assets: []map[string]any{usdtAssetRow("4000000000", "3000000000", 1, 1)}, edges: []map[string]any{in, out}}
	tool := newTestToolWith(t, chain, &fakeLabels{}, withLists(path))
	for i := 0; i < 2; i++ {
		rep := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))
		got := map[string]string{}
		for _, f := range flagsOf(rep, "direct_sanctions") {
			got[f["detail"].(map[string]any)["direction"].(string)] = listsIn(f)[0]["transfers_vs_designation"].(string)
		}
		if got["received"] != "before" || got["sent"] != "on_or_after" {
			t.Errorf("report %d: timings %v, want received before, sent on_or_after", i+1, got)
		}
	}
	if l := tool.m.lists.match("tron", addr); l[0].Timing != "" {
		t.Errorf("a report wrote %q into the loaded list", l[0].Timing)
	}
}

// TestSanctionsListDataErrors: a file that cannot be read whole and right leaves
// the tool loaded and refusing; nothing is skipped.
func TestSanctionsListDataErrors(t *testing.T) {
	a, b := ofacSeven[0], ofacSeven[1]
	ok := rowJSON("tron", a, "EXAMPLE PARTY", "2026-09-01")
	ofac := func(rows ...string) string { return fileJSON(listJSON("OFAC SDN", "2026-10-16", rows...)) }
	badChecksum := a[:len(a)-1] + "K"
	for name, c := range map[string]struct{ body, want string }{
		"empty file":                {"", "empty"},
		"not JSON":                  {"lists:\n  - name: OFAC SDN\n", "invalid character"},
		"cut short":                 {ofac(ok)[:60], "unexpected EOF"},
		"not UTF-8":                 {strings.Replace(ofac(ok), "EXAMPLE PARTY", "EXAMPLE \xff", 1), "UTF-8"},
		"text after the document":   {ofac(ok) + ofac(ok), "after the document"},
		"null":                      {"null", "no list"},
		"no list":                   {fileJSON(), "no list"},
		"a list without addresses":  {fileJSON(listJSON("OFAC SDN", "2026-10-16", ok), listJSON("UK OFSI", "2026-10-16")), `"UK OFSI": the list holds no address`},
		"a list of null":            {`{"lists": [null]}`, "list 1: name"},
		"unknown key":               {strings.Replace(ofac(ok), `"entity"`, `"entry"`, 1), `unknown field "entry"`},
		"a key given twice":         {`{"lists": [{"name": "OFAC SDN", "as_of": "2026-10-16", "addresses": [` + ok + `], "addresses": [` + rowJSON("tron", b, "", "") + `]}]}`, `"addresses" is given twice`},
		"a key twice, another case": {`{"lists": [{"name": "OFAC SDN", "as_of": "2026-10-16", "Addresses": [` + ok + `], "addresses": [` + rowJSON("tron", b, "", "") + `]}]}`, `"addresses" is given twice`},
		"no list name":              {fileJSON(listJSON("", "2026-10-16", ok)), "name"},
		"spaces around a list name": {fileJSON(listJSON("OFAC SDN ", "2026-10-16", ok)), "spaces"},
		"a list name on two lines":  {fileJSON(listJSON("OFAC\nSDN", "2026-10-16", ok)), "name"},
		"two lists of one name":     {fileJSON(listJSON("OFAC SDN", "2026-10-16", ok), listJSON("OFAC sdn", "2026-10-16", ok)), "listed twice"},
		"no as_of":                  {fileJSON(listJSON("OFAC SDN", "", ok)), "as_of"},
		"as_of not a date":          {fileJSON(listJSON("OFAC SDN", "16.10.2026", ok)), "as_of"},
		"unknown chain":             {ofac(rowJSON("litecoin", "LcHKx", "", "")), `chain "litecoin"`},
		"no chain":                  {ofac(rowJSON("", a, "", "")), "chain"},
		"no address":                {ofac(rowJSON("tron", "", "", "")), "Tron address"},
		"an address of another chain": {ofac(rowJSON("ethereum", a, "", "")),
			"Ethereum address"},
		"a Tron address cut short":         {ofac(rowJSON("tron", a[:33], "", "")), "Tron address"},
		"a mistyped Tron address":          {ofac(rowJSON("tron", badChecksum, "", "")), "checksum"},
		"spaces around an address":         {ofac(rowJSON("tron", a+" ", "", "")), "Tron address"},
		"an Ethereum address cut short":    {ofac(rowJSON("ethereum", "0x12", "", "")), "Ethereum address"},
		"a mistyped Bitcoin address":       {ofac(rowJSON("bitcoin", "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNb", "", "")), "checksum"},
		"a mistyped bech32 address":        {ofac(rowJSON("bitcoin", "bc1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdp", "", "")), "checksum"},
		"a bech32 address in two cases":    {ofac(rowJSON("bitcoin", "bc1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5MDQ", "", "")), "case"},
		"a testnet address":                {ofac(rowJSON("bitcoin", "tb1qw508d6qejxtdg4y5r3zarvary0c5xw7kxpjzsx", "", "")), "not a Bitcoin address"},
		"a Tron address as Bitcoin":        {ofac(rowJSON("bitcoin", a, "", "")), "Bitcoin address"},
		"a date that is not a date":        {ofac(rowJSON("tron", a, "", "2026-9-1")), "designated_on"},
		"designated after the list's date": {ofac(rowJSON("tron", a, "", "2026-10-17")), "later than as_of"},
		"an entity on two lines":           {ofac(rowJSON("tron", a, "EXAMPLE\nPARTY", "")), "entity"},
		"a duplicate with another entity":  {ofac(ok, rowJSON("tron", a, "ANOTHER PARTY", "2026-09-01")), "conflicting"},
		"a duplicate with another date":    {ofac(ok, rowJSON("tron", a, "EXAMPLE PARTY", "2026-09-02")), "conflicting"},
		"a duplicate without the date":     {ofac(ok, rowJSON("tron", a, "EXAMPLE PARTY", "")), "conflicting"},
		"a duplicate in another case": {ofac(rowJSON("ethereum", "0xAbCdEf0000000000000000000000000000000001", "ONE", ""),
			rowJSON("ethereum", "0xabcdef0000000000000000000000000000000001", "TWO", "")), "conflicting"},
	} {
		refusedBy(t, name, writeLists(t, c.body), c.want)
	}
	// The file itself.
	dir := t.TempDir()
	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, bytes.Repeat([]byte(" "), maxListsBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ path, want string }{
		"a missing file":         {filepath.Join(dir, "missing.json"), "no such file"},
		"a folder":               {dir, "directory"},
		"a file over the limit":  {big, "larger than"},
		"a missing file, by URL": {"https://example.org/lists.json", "no such file"},
	} {
		refusedBy(t, name, c.path, c.want)
	}
}

// refusedBy checks that a data file leaves the tool loaded and not usable, with
// the reason and the resolved path kept for the log.
func refusedBy(t *testing.T, name, path, want string) {
	t.Helper()
	mc := loadMethodConfig(t)
	withLists(path)(&mc)
	m, err := compileMethod(mc)
	if err != nil {
		t.Errorf("%s: %v, want the tool to load", name, err)
		return
	}
	if m.lists == nil || m.lists.err == nil {
		t.Errorf("%s: the lists are usable, want an error", name)
		return
	}
	abs, _ := filepath.Abs(path)
	if s := m.lists.err.Error(); !strings.Contains(s, want) || m.lists.path != abs {
		t.Errorf("%s: error %q on %q does not say %q on %q", name, s, m.lists.path, want, abs)
	}
}

// TestSanctionsListConfigErrors: a mistake in the configuration itself refuses
// the start.
func TestSanctionsListConfigErrors(t *testing.T) {
	dir := t.TempDir()
	for name, c := range map[string]struct{ path, want string }{
		"no path":               {"", "file is required"},
		"a YAML file":           {filepath.Join(dir, "lists.yaml"), "YAML"},
		"a YAML file, .YML":     {filepath.Join(dir, "lists.YML"), "YAML"},
		"a YAML file, relative": {"cfg/lists.yml", "YAML"},
	} {
		mc := loadMethodConfig(t)
		withLists(c.path)(&mc)
		if _, err := compileMethod(mc); err == nil {
			t.Errorf("%s: loaded, want an error", name)
		} else if !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "sanctionsLists") {
			t.Errorf("%s: error %q does not say %q", name, err, c.want)
		}
	}
	// The entity type of a match must be one the flag stands for, whatever the
	// data file holds.
	for _, path := range []string{sevenFile(t), filepath.Join(dir, "missing.json")} {
		mc := loadMethodConfig(t)
		withLists(path)(&mc)
		mc.Thresholds.DirectSanctionsTypes = []string{"Terrorism Financing"}
		if _, err := compileMethod(mc); err == nil || !strings.Contains(err.Error(), "direct_sanctions_types") {
			t.Errorf("lists without the Sanctions type: %v, want an error", err)
		}
	}
}

// TestSanctionsListFailClosed: with a bad data file every call is refused, in
// every format, before any statement, with one text that names neither the file
// nor what is in it; a good file read by the next initialization works.
func TestSanctionsListFailClosed(t *testing.T) {
	addr := ofacSeven[0]
	path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", addr, "EXAMPLE PARTY", ""), rowJSON("tron", addr, "SECRET PARTY", ""))))
	chain, labels := contactChain(addr), &fakeLabels{}
	calls := func(tool Tool) (texts []string, refused int) {
		t.Helper()
		for _, p := range []map[string]any{
			{"chain": "tron", "address": at5Target, "format": "json"},
			{"chain": "tron", "address": at5Target, "format": "markdown"},
			{"chain": "tron", "address": at5Target, "format": "csv"},
			{"chain": "tron", "address": at5Target, "view": "all"},
			{"chain": "tron", "address": "not an address"},
			{"chain": "bitcoin", "address": btcTarget},
			{"chain": "no chain", "address": at5Target, "format": "pdf"},
		} {
			_, err := tool.Invoke(context.Background(), chain, mustParams(t, tool, p), "")
			if err == nil {
				texts = append(texts, "answered")
				continue
			}
			texts = append(texts, err.Error())
			if err.Error() == sanctionsListsRefusal {
				refused++
				// A server error would be HTTP 500 on every call of one tool, and
				// look like a failing node; an agent error is an answer.
				if err.Category() != util.CategoryAgent {
					t.Errorf("category %v, want an agent error", err.Category())
				}
			}
		}
		return texts, refused
	}
	tool := newTestToolWith(t, chain, labels, withLists(path))
	texts, refused := calls(tool)
	if refused != len(texts) {
		t.Errorf("%d of %d calls refused with the constant text: %q", refused, len(texts), texts)
	}
	if n := len(chain.statements) + len(labels.statements); n != 0 {
		t.Errorf("a refused call sent %d statements", n)
	}
	for _, s := range []string{path, filepath.Base(path), addr, "PARTY", "OFAC", "conflicting"} {
		if strings.Contains(sanctionsListsRefusal, s) {
			t.Errorf("the refusal names %q: %s", s, sanctionsListsRefusal)
		}
	}
	if sanctionsListsRefusal == "" {
		t.Error("the refusal is empty")
	}

	// A good file works again, and a bad one read later refuses again: what a
	// reload does is initialize the tool anew.
	good := fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", addr, "EXAMPLE PARTY", "")))
	if err := os.WriteFile(path, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, refused := calls(tool); refused == 0 {
		t.Error("a loaded tool read the file again by itself")
	}
	again := newTestToolWith(t, chain, labels, withLists(path))
	if texts, refused := calls(again); refused != 0 || texts[0] != "answered" {
		t.Errorf("a good file: %q", texts)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if texts, refused := calls(newTestToolWith(t, chain, labels, withLists(path))); refused != len(texts) {
		t.Errorf("a bad file at a later initialization: %q", texts)
	}
}

// TestSanctionsListLoads: what is not an error, so the errors above are not
// refusals of everything.
func TestSanctionsListLoads(t *testing.T) {
	mc := loadMethodConfig(t)
	a := ofacSeven[0]
	withLists(writeLists(t, "\n"+fileJSON(
		listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", a, "EXAMPLE PARTY", "2026-10-16"),
			// The same entry under another ticker.
			rowJSON("tron", a, "EXAMPLE PARTY", "2026-10-16"),
			rowJSON("ethereum", "0xAbCdEf0000000000000000000000000000000001", "ONE", ""),
			rowJSON("ethereum", "0xabcdef0000000000000000000000000000000001", "ONE", ""),
			rowJSON("bitcoin", btcSanc, "Société «Пример»", ""),
			rowJSON("bitcoin", btcExch, "", ""),
			rowJSON("bitcoin", "BC1QAR0SRRR7XFKVY5L643LYDNW9RE59GTZZWF5MDQ", "", "")),
		listJSON("UK OFSI", "2026-10-15", rowJSON("tron", a, "Example Company Limited", "2026-10-01")))+"\n"))(&mc)
	m, err := compileMethod(mc)
	if err != nil {
		t.Fatalf("compileMethod: %v", err)
	}
	if m.lists == nil {
		t.Fatal("no lists were loaded")
	}
	if n := len(m.lists.match("tron", a)); n != 2 {
		t.Errorf("%d lists name the address on tron, want 2", n)
	}
	if n := len(m.lists.match("bitcoin", a)); n != 0 {
		t.Errorf("a Tron entry matches on bitcoin")
	}
	got, _ := json.Marshal(m.lists.out.Lists)
	want := `[{"list":"OFAC SDN","as_of":"2026-10-16","addresses":{"bitcoin":3,"ethereum":1,"tron":1}},{"list":"UK OFSI","as_of":"2026-10-15","addresses":{"tron":1}}]`
	if string(got) != want {
		t.Errorf("lists = %s, want %s", got, want)
	}
}

// TestSanctionsListAddressForms: the form an address is matched in, per chain.
func TestSanctionsListAddressForms(t *testing.T) {
	for _, c := range [][3]string{
		{"tron", ofacSeven[0], ofacSeven[0]},
		{"ethereum", "0xAbCdEf0000000000000000000000000000000001", "0xabcdef0000000000000000000000000000000001"},
		{"bitcoin", btcTarget, btcTarget},
		{"bitcoin", btcExch, btcExch},
		{"bitcoin", btcPlain, btcPlain},
		{"bitcoin", strings.ToUpper(btcPlain), btcPlain},
		// BIP-350: a version 1 address (bech32m).
		{"bitcoin", "bc1p0xlxvlhemja6c4dqv22uapctqupfhlxm9h8z3k2e72q4k9hcz7vqzk5jj0", "bc1p0xlxvlhemja6c4dqv22uapctqupfhlxm9h8z3k2e72q4k9hcz7vqzk5jj0"},
		// BIP-173: version 0, a 32-byte program.
		{"bitcoin", "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3", "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3"},
	} {
		if got, err := listAddress(c[0], c[1]); err != nil || got != c[2] {
			t.Errorf("listAddress(%s, %s) = %q, %v, want %q", c[0], c[1], got, err, c[2])
		}
	}
	for _, c := range [][2]string{
		// BIP-350's invalid addresses: the other encoding's checksum, a version 0 program of 16 bytes.
		{"bitcoin", "bc1p0xlxvlhemja6c4dqv22uapctqupfhlxm9h8z3k2e72q4k9hcz7vqh2y7hd"},
		{"bitcoin", "bc1qr508d6qejxtdg4y5r3zarvaryv98gj9p"},
		{"bitcoin", "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kemeawh"},
		// A Tron address's bytes under Bitcoin's alphabet: the version byte is wrong.
		{"bitcoin", "3" + ofacSeven[0][1:]},
		{"tron", strings.ToLower(ofacSeven[0])},
		{"tron", "41" + strings.Repeat("0", 40)},
		{"ethereum", strings.Repeat("a", 40)},
		{"ethereum", "0X" + strings.Repeat("a", 40)},
		{"solana", ofacSeven[0]},
	} {
		if got, err := listAddress(c[0], c[1]); err == nil {
			t.Errorf("listAddress(%s, %s) = %q, want an error", c[0], c[1], got)
		}
	}
}

// TestSanctionsListAddressVersions: an address with a checksum that holds, and
// the first character of its chain, but another network's version byte.
func TestSanctionsListAddressVersions(t *testing.T) {
	encode := func(version, fill byte) string {
		raw := append([]byte{version}, bytes.Repeat([]byte{fill}, 20)...)
		h := sha256.Sum256(raw)
		h = sha256.Sum256(h[:])
		n, s := new(big.Int).SetBytes(append(raw, h[:4]...)), ""
		for n.Sign() > 0 {
			d := new(big.Int)
			n.DivMod(n, big.NewInt(58), d)
			s = string(b58Alphabet[d.Int64()]) + s
		}
		return s
	}
	for _, c := range []struct {
		chain       string
		good, other byte
		first       string
		shape       *regexp.Regexp
	}{
		{"tron", 0x41, 0x42, "T", tronAddressRe},
		{"bitcoin", 0x05, 0x06, "3", bitcoinAddressRe},
	} {
		if a := encode(c.good, 1); !strings.HasPrefix(a, c.first) {
			t.Fatalf("the encoder is wrong: %s", a)
		} else if _, err := listAddress(c.chain, a); err != nil {
			t.Errorf("%s %s: %v", c.chain, a, err)
		}
		a := encode(c.other, 0)
		if !strings.HasPrefix(a, c.first) || !c.shape.MatchString(a) {
			t.Fatalf("%s: version %#x gives %s, not a look-alike", c.chain, c.other, a)
		}
		if _, err := listAddress(c.chain, a); err == nil {
			t.Errorf("%s %s of version %#x was accepted", c.chain, a, c.other)
		}
	}
}

// TestSanctionsListEveryChain: a match end to end on each chain, the list's
// spelling of the address differing from the chain's where it can.
func TestSanctionsListEveryChain(t *testing.T) {
	ethListed := "0xabcdef0000000000000000000000000000000001"
	path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16",
		rowJSON("tron", ofacSeven[0], "EXAMPLE PARTY", ""),
		rowJSON("ethereum", "0xABCDEF0000000000000000000000000000000001", "EXAMPLE PARTY", "2026-09-02"),
		rowJSON("bitcoin", strings.ToUpper(btcPlain), "EXAMPLE PARTY", "2026-09-02"),
		rowJSON("bitcoin", btcExch, "EXAMPLE PARTY", "2026-09-01"))))

	tron := contactChain(ofacSeven[0])
	tt := newTestToolWith(t, tron, &fakeLabels{}, withLists(path))
	eth := &fakeEthChain{price: "2500", assets: []map[string]any{ethNativeAssetRow("2000000000000000000", "0", 1, 0)},
		edges: []map[string]any{edgeRow("in", ethListed, "2000000000000000000", "2000000000000000000", "2000000000000000000", 1,
			[4]string{"1", "1", "2000000000000000000", "2000000000000000000"}, "0xaa")}}
	et := newEthTestToolWith(t, eth, &fakeLabels{}, withLists(path))
	btc := btcSampleChain()
	bt := newBtcTestTool(t, btc, &fakeLabels{})
	setLists(t, &bt, path)

	for _, c := range []struct {
		chain, target string
		tool          Tool
		src           sources.Source
		want          []string
	}{
		{"tron", at5Target, tt, tron, []string{ofacSeven[0]}},
		{"ethereum", ethTarget, et, eth, []string{ethListed}},
		{"bitcoin", btcTarget, bt, btc, []string{btcExch, btcPlain}},
	} {
		out := decode(t, invokeReport(t, c.tool, c.src, map[string]any{"chain": c.chain, "address": c.target}))
		var got []string
		for _, f := range flagsOf(out, "direct_sanctions") {
			cp := f["detail"].(map[string]any)["counterparty"].(string)
			got = append(got, cp)
			// The times of the Bitcoin and Ethereum counterparties are compared too.
			want := map[string]any{ofacSeven[0]: nil, ethListed: "spans", btcPlain: "before", btcExch: "on_or_after"}[cp]
			if tm := listsIn(f)[0]["transfers_vs_designation"]; tm != want {
				t.Errorf("%s %s: transfers_vs_designation = %v, want %v", c.chain, cp, tm, want)
			}
		}
		slices.Sort(got)
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: direct_sanctions on %v, want %v", c.chain, got, c.want)
		}
	}

	// A list entry of one chain is not a match on another.
	foreign := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("bitcoin", btcExch, "", ""))))
	tr := contactChain(ofacSeven[0])
	ft := newTestToolWith(t, tr, &fakeLabels{}, withLists(foreign))
	out := decode(t, invokeReport(t, ft, tr, map[string]any{"chain": "tron", "address": at5Target}))
	if n := len(flagsOf(out, "direct_sanctions")); n != 0 {
		t.Errorf("a Bitcoin list raised %d flags on Tron", n)
	}
	if !strings.Contains(fmt.Sprint(out["params"].(map[string]any)["notes"]), "OFAC SDN as of 2026-10-16 (no tron addresses)") {
		t.Errorf("the note does not say the list has no Tron address: %v", out["params"].(map[string]any)["notes"])
	}
}

// setLists loads a data file into a tool built without it.
func setLists(t *testing.T, tool *Tool, path string) {
	t.Helper()
	mc := loadMethodConfig(t)
	withLists(path)(&mc)
	m, err := compileMethod(mc)
	if err != nil {
		t.Fatalf("compileMethod: %v", err)
	}
	tool.m.lists = m.lists
}

// TestSanctionsListExchangeGuard: the exchange guard turns a provider's row
// into evidence; it cannot hide a list match, and a list match does not undo
// the guard.
func TestSanctionsListExchangeGuard(t *testing.T) {
	addr := ofacSeven[2]
	rows := []map[string]any{
		{"label_type": "cex-hot-wallet", "label_value": "okx-hot-8", "source": srcVerified, "recorded_at": "2026-08-19 18:13:40"},
		{"label_type": "money-laundering", "label_value": "money-laundering", "source": srcOnDemand, "recorded_at": "2026-11-30 08:40:12"},
	}
	run := func(change func(*MethodConfig)) map[string]any {
		chain := contactChain(addr)
		tool := newTestToolWith(t, chain, &fakeLabels{rows: map[string][]map[string]any{addr: rows}}, change)
		return decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))
	}
	path := sevenFile(t)
	guard := run(withExchangeGuard)
	both := run(func(mc *MethodConfig) { withExchangeGuard(mc); withLists(path)(mc) })
	if n := len(flagsOf(guard, "direct_sanctions")); n != 0 {
		t.Fatalf("the guard alone: %d direct_sanctions flags", n)
	}
	fs := flagsOf(both, "direct_sanctions")
	if len(fs) != 1 || fs[0]["detail"].(map[string]any)["list_source"] != "OFAC SDN" {
		t.Errorf("guard and list: flags %v, want one from the list", both["flags"])
	}
	if sc := guard["score"].(map[string]any); sc["value"] != float64(36) {
		t.Errorf("the guard alone: score %v, want 36", sc["value"])
	}
	if sc := both["score"].(map[string]any); sc["value"] != float64(100) || sc["direct_floor_from"].(map[string]any)["entity_type"] != "Sanctions" {
		t.Errorf("guard and list: score %v, want 100 from Sanctions", sc)
	}
	// The guard still holds: the provider's row is shown, never a type.
	conn := connByType(both, "Sanctions")
	if conn == nil || fmt.Sprint(conn["guarded_labels"]) != "[money-laundering]" || fmt.Sprint(conn["other_types"]) != "["+licenceUnknownType+"]" {
		t.Errorf("the guard is undone: %v", both["connections"])
	}
}

// TestSanctionsListReach: where a list alone shows. A dust-only contact, a
// contact in another asset and an address behind the first hop are treated as a
// sanctions label is; a direction the report leaves out stays out.
func TestSanctionsListReach(t *testing.T) {
	addr := ofacSeven[3]
	path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", addr, "EXAMPLE PARTY", "2026-09-01"))))
	invoke := func(chain *fakeChain, p map[string]any) map[string]any {
		tool := newTestToolWith(t, chain, &fakeLabels{}, withLists(path))
		p["chain"], p["address"] = "tron", at5Target
		return decode(t, invokeReport(t, tool, chain, p))
	}
	// named: the flags of a type, each of which must name the list.
	named := func(name string, out map[string]any, typ string, n int) {
		t.Helper()
		fs := flagsOf(out, typ)
		if len(fs) != n {
			t.Errorf("%s: %d %s flags, want %d: %v", name, len(fs), typ, n, out["flags"])
		}
		for _, f := range fs {
			d := f["detail"].(map[string]any)
			if ls := listsIn(f); d["list_source"] != "OFAC SDN" || len(ls) != 1 || ls[0]["designated_on"] != "2026-09-01" || d["counterparty"] != addr {
				t.Errorf("%s: the flag does not name the list: %v", name, d)
			}
		}
		if len(out["flags"].([]any)) != n {
			t.Errorf("%s: other flags: %v", name, out["flags"])
		}
	}
	dust := &fakeChain{assets: []map[string]any{usdtAssetRow("1000000", "0", 1, 0)},
		edges: []map[string]any{edgeRow("in", addr, "1000000", "0", "1000000", 1, [4]string{"1", "1", "1000000", "0"}, "aa")}}
	named("dust only", invoke(dust, map[string]any{}), "risky_dust", 1)

	other := contactChain(plainSender)
	other.other = []map[string]any{edgeRow("out", addr, "500", "500", "500", 9, [4]string{"1", "9", "500", "500"}, "ff")}
	named("another asset", invoke(other, map[string]any{}), "other_asset_direct_risk", 1)

	twoWay := func() *fakeChain {
		return &fakeChain{assets: []map[string]any{usdtAssetRow("4000000000", "4000000000", 1, 1)}, edges: []map[string]any{
			edgeRow("in", plainSender, "4000000000", "4000000000", "4000000000", 1, [4]string{"1", "1", "4000000000", "4000000000"}, "aa"),
			edgeRow("out", addr, "4000000000", "4000000000", "4000000000", 1, [4]string{"1", "1", "4000000000", "4000000000"}, "bb")}}
	}
	named("the direction left out", invoke(twoWay(), map[string]any{"direction": "received"}), "direct_sanctions", 0)
	named("the direction asked for", invoke(twoWay(), map[string]any{"direction": "sent"}), "direct_sanctions", 1)

	// Hop 2: the branch ends at the listed address, which is a connection there.
	g, src := graphWith(t, addr, func(g graph) string { return g.l })
	hop2 := func(change func(*MethodConfig)) map[string]any {
		chain := src().(*fakeChain)
		tool := newTestToolWith(t, chain, &fakeLabels{rows: g.labels.rows}, change)
		return decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": g.target, "view": "all", "max_hops": 3, "min_amount_usd": 10.0}))
	}
	off, on := hop2(nil), hop2(withLists(path))
	if !strings.Contains(fmt.Sprint(off["unnamed_connections"]), addr) {
		t.Fatalf("the listed address is not in the search without the list, the check proves nothing: %v", off["unnamed_connections"])
	}
	conn := connByType(on, "Sanctions")
	if conn == nil || conn["entity"] != "EXAMPLE PARTY" || conn["label_source"] != "OFAC SDN" || conn["received_shortest_hops"] != float64(2) {
		t.Errorf("hop 2: %v, want a connection named by the list", on["connections"])
	}
	if strings.Contains(fmt.Sprint(on["unnamed_connections"]), addr) {
		t.Errorf("hop 2: the branch did not end at the listed address: %v", on["unnamed_connections"])
	}
	if len(flagsOf(on, "direct_sanctions")) != 0 {
		t.Errorf("hop 2 raised direct_sanctions: %v", on["flags"])
	}
	if a, b := on["score"].(map[string]any)["value"].(float64), off["score"].(map[string]any)["value"].(float64); a <= b {
		t.Errorf("hop 2: score %v with the list, %v without it", a, b)
	}
}

// TestSanctionsListNaming: which row names the entity.
func TestSanctionsListNaming(t *testing.T) {
	addr := ofacSeven[5]
	for _, c := range []struct {
		name, entity string // the list's entity
		rows         []map[string]any
		want, source string
		others       string
	}{
		{"the list alone", "EXAMPLE PARTY", nil, "EXAMPLE PARTY", "OFAC SDN", "<nil>"},
		{"a list without a name", "", nil, "Sanctions (unnamed) " + addr, "OFAC SDN", "<nil>"},
		// A sanctions-list label names the entity: the same party's other labelled
		// addresses carry that name, and one entity stays one connection.
		{"an ofac label", "EXAMPLE PARTY", []map[string]any{ofacRow()}, "example-party", "ofac", "[OFAC SDN]"},
		{"a uk-ofsi label", "EXAMPLE PARTY", []map[string]any{labelOf("sanctioned-entity", "sanctioned-by-uk-example-company", "uk-ofsi")}, "example-company", "uk-ofsi", "[OFAC SDN]"},
		// Any other source is outranked, as an ofac row outranks it.
		{"a vendor's sanctions label", "EXAMPLE PARTY", []map[string]any{labelOf("sanctioned-entity", "sanctioned-another-name", "vendor-x")}, "EXAMPLE PARTY", "OFAC SDN", "[vendor-x]"},
		{"a curated sanctions label", "EXAMPLE PARTY", []map[string]any{labelOf("sanctioned-entity", "sanctioned-another-name", srcVerified)}, "EXAMPLE PARTY", "OFAC SDN", "[" + srcVerified + "]"},
		// The list's text is a name, never a label value: the label map would make
		// evidence of the first, another type of the second, another name of the third.
		{"a name the label map keeps as evidence", "sanctioned-entity-binance", nil, "sanctioned-entity-binance", "OFAC SDN", "<nil>"},
		{"a name the label map types otherwise", "israeli-seizure-order-aso-1", nil, "israeli-seizure-order-aso-1", "OFAC SDN", "<nil>"},
		{"a name the entity key would strip", "sanctioned-by-ofac-example-hot-1", nil, "sanctioned-by-ofac-example-hot-1", "OFAC SDN", "<nil>"},
	} {
		path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", addr, c.entity, ""))))
		chain := contactChain(addr)
		tool := newTestToolWith(t, chain, &fakeLabels{rows: map[string][]map[string]any{addr: c.rows}}, withLists(path))
		out := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))
		conn := connByType(out, "Sanctions")
		if conn == nil || conn["entity"] != c.want || conn["label_source"] != c.source || conn["label_source_class"] != "sanctions-list" || fmt.Sprint(conn["other_sources"]) != c.others {
			t.Errorf("%s: connection %v, want %s from %s, other sources %s", c.name, conn, c.want, c.source, c.others)
		}
		fs := flagsOf(out, "direct_sanctions")
		if len(fs) != 1 || fs[0]["detail"].(map[string]any)["entity"] != c.want {
			t.Errorf("%s: flags %v, want one that names %s", c.name, fs, c.want)
		}
	}
}

// TestSanctionsListLabelNamesFirst: a label of a sanctions list names the entity
// by the rule itself, not by its place in sourcePreference.
func TestSanctionsListLabelNamesFirst(t *testing.T) {
	addr := ofacSeven[5]
	path := sevenFile(t)
	for name, pref := range map[string][]string{"no preference": nil, "the list preferred": {"OFAC SDN", "ofac"}} {
		chain := contactChain(addr)
		tool := newTestToolWith(t, chain, &fakeLabels{rows: map[string][]map[string]any{addr: {ofacRow()}}}, func(mc *MethodConfig) {
			mc.SourcePreference = pref
			withLists(path)(mc)
		})
		out := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))
		if c := connByType(out, "Sanctions"); c == nil || c["entity"] != "example-party" || c["label_source"] != "ofac" {
			t.Errorf("%s: connection %v, want the label's name", name, c)
		}
	}
}

// TestSanctionsListClassIsItsOwn: a list's row is of the sanctions-list class
// whatever labelSources makes of a source of that name (here: community, which
// never scores).
func TestSanctionsListClassIsItsOwn(t *testing.T) {
	addr := ofacSeven[5]
	path := writeLists(t, fileJSON(listJSON("bitcoinabuse", "2026-10-16", rowJSON("tron", addr, "EXAMPLE PARTY", ""))))
	rows := map[string][]map[string]any{addr: {labelOf("cex-hot-wallet", "okx-hot-8", srcVerified)}}
	chain := contactChain(addr)
	tool := newTestToolWith(t, chain, &fakeLabels{rows: rows}, withLists(path))
	out := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))
	if c := connByType(out, "Sanctions"); c == nil || c["label_source_class"] != "sanctions-list" || c["community_types"] != nil {
		t.Errorf("connections %v, want Sanctions of the sanctions-list class", out["connections"])
	}
	if sc := out["score"].(map[string]any); sc["direct_floor"] != float64(100) {
		t.Errorf("score %v, want a floor of 100", sc)
	}
	// A community row beside it is shown, and left out of the score.
	beside := contactChain(addr)
	bt := newTestToolWith(t, beside, &fakeLabels{rows: map[string][]map[string]any{addr: {labelOf("scam", "scam-somebody", "bitcoinabuse")}}}, withLists(path))
	out = decode(t, invokeReport(t, bt, beside, map[string]any{"chain": "tron", "address": at5Target}))
	if c := connByType(out, "Sanctions"); c == nil || c["other_types"] != nil || fmt.Sprint(c["community_types"]) != "[Scam]" {
		t.Errorf("connections %v, want the community row among community_types only", out["connections"])
	}
	dust := &fakeChain{assets: []map[string]any{usdtAssetRow("1000000", "0", 1, 0)},
		edges: []map[string]any{edgeRow("in", addr, "1000000", "0", "1000000", 1, [4]string{"1", "1", "1000000", "0"}, "aa")}}
	dt := newTestToolWith(t, dust, &fakeLabels{}, withLists(path))
	if out := decode(t, invokeReport(t, dt, dust, map[string]any{"chain": "tron", "address": at5Target})); len(flagsOf(out, "risky_dust")) != 1 {
		t.Errorf("flags %v, want risky_dust", out["flags"])
	}
}

// TestSanctionsListLabelOfTheSameSource: a row of the labels source is never
// taken for a list's, whatever its source is called.
func TestSanctionsListLabelOfTheSameSource(t *testing.T) {
	m := loadMethod(t)
	a := m.classify("tron", []labelRow{{LabelType: "sanctioned-entity", Value: "sanctioned-entity-binance", Source: "OFAC SDN"}})
	if len(a.Types) != 0 || len(a.Evidence) != 1 {
		t.Errorf("a label row named like a list is typed: %+v", a)
	}
}

// TestSanctionsListAddsNoFlag: what the lists add to a finished report is
// detail: a flag on a listed counterparty gets the list, and no flag is made.
func TestSanctionsListAddsNoFlag(t *testing.T) {
	mc := loadMethodConfig(t)
	withLists(sevenFile(t))(&mc)
	m, err := compileMethod(mc)
	if err != nil {
		t.Fatal(err)
	}
	flags := []flagOut{
		{Type: "pass_through", Detail: map[string]any{"first_receipt": "2026-08-30 10:36:03"}},
		{Type: "poisoning", Detail: map[string]any{"count": 1}},
		{Type: "direct_sanctions", Detail: map[string]any{"counterparty": plainSender, "direction": "received"}},
		{Type: "direct_sanctions", Detail: map[string]any{"counterparty": ofacSeven[0], "direction": "received"}},
		{Type: "risky_dust", Detail: map[string]any{"counterparty": ofacSeven[1], "direction": "sent"}},
	}
	m.lists.annotate(flags, "tron")
	if len(flags) != 5 {
		t.Errorf("%d flags, want the 5 given", len(flags))
	}
	for i, f := range flags {
		if _, got := f.Detail["list_source"]; got != (i >= 3) {
			t.Errorf("flag %d (%s): list_source present %v", i, f.Type, got)
		}
	}
	var none *sanctionsLists
	none.annotate(flags, "tron")
	if rows := none.withRow("tron", ofacSeven[0], nil); rows != nil {
		t.Errorf("no lists, and a row: %v", rows)
	}
}

// selfFlag is the one flag about the reported address itself.
func selfFlag(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	var self []map[string]any
	for _, f := range flagsOf(out, "direct_sanctions") {
		if f["detail"].(map[string]any)["direction"] == "self" {
			self = append(self, f)
		}
	}
	if len(self) != 1 {
		t.Errorf("%d flags about the address itself, want 1: %v", len(self), out["flags"])
		return nil
	}
	return self[0]
}

// TestSanctionsListSelf: the reported address itself on a list, in the three
// formats, with its own term of the score.
func TestSanctionsListSelf(t *testing.T) {
	path := writeLists(t, fileJSON(
		listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", at5Target, "EXAMPLE PARTY", "2026-09-01"), rowJSON("tron", ofacSeven[0], "ANOTHER PARTY", "2026-09-01")),
		listJSON("UK OFSI", "2026-10-15", rowJSON("tron", at5Target, "", ""))))
	run := func(cp string, p map[string]any) (map[string]any, string, string) {
		chain := contactChain(cp)
		tool := newTestToolWith(t, chain, &fakeLabels{}, withLists(path))
		q := func() map[string]any {
			o := map[string]any{"chain": "tron", "address": at5Target}
			for k, v := range p {
				o[k] = v
			}
			return o
		}
		return decode(t, invokeReport(t, tool, chain, q())), textOf(t, tool, chain, q(), "markdown"), textOf(t, tool, chain, q(), "csv")
	}
	out, md, doc := run(plainSender, nil)
	f := selfFlag(t, out)
	if f == nil {
		return
	}
	d := f["detail"].(map[string]any)
	for k, want := range map[string]any{"address": at5Target, "entity": "EXAMPLE PARTY", "entity_type": "Sanctions", "list_source": "OFAC SDN, UK OFSI"} {
		if d[k] != want {
			t.Errorf("detail.%s = %v, want %v", k, d[k], want)
		}
	}
	if note, _ := d["note"].(string); !strings.Contains(note, "sets own_listing in the score") {
		t.Errorf("the flag does not say what it does to the score: %v", d)
	}
	for _, k := range []string{"counterparty", "amount", "transfers", "first", "last"} {
		if _, ok := d[k]; ok {
			t.Errorf("detail.%s = %v, of an address that is no counterparty", k, d[k])
		}
	}
	for _, l := range listsIn(f) {
		if _, ok := l["transfers_vs_designation"]; ok {
			t.Errorf("a transfer timing on the address itself: %v", l)
		}
	}
	if ls := listsIn(f); len(ls) != 2 || ls[0]["designated_on"] != "2026-09-01" {
		t.Errorf("sanctions_lists: %v", ls)
	}
	if ev, ok := f["evidence_txs"].([]any); !ok || len(ev) != 0 {
		t.Errorf("evidence_txs = %v, want an empty list", f["evidence_txs"])
	}
	// The listing is a term of the score of its own: what the counterparties give
	// (one, unlabelled) and the direct floor are what they were.
	if sc := out["score"].(map[string]any); sc["value"] != float64(100) || sc["own_listing"] != float64(100) || sc["received_score"] != float64(45) ||
		sc["direct_floor"] != float64(0) || sc["direct_floor_from"] != nil || len(out["connections"].([]any)) != 0 {
		t.Errorf("score: %v, connections %v", sc, out["connections"])
	}
	if f := out["score"].(map[string]any)["formula"].(string); !strings.Contains(f, "score = max(received_score, sent_score, direct_floor, own_listing)") || !strings.Contains(f, "own_listing = the weight of the direct sanctions type a sanctions list gives the address itself") {
		t.Errorf("the formula does not name the term: %s", f)
	}
	if v := out["at_a_glance"].(map[string]any)["score"]; v != float64(100) {
		t.Errorf("at_a_glance.score = %v", v)
	}
	if lb := out["summary"].(map[string]any)["labels"].(map[string]any); lb["owner"] != "EXAMPLE PARTY" || lb["owner_type"] != "Sanctions" {
		t.Errorf("summary.labels: %v", lb)
	}
	if st := out["at_a_glance"].(map[string]any)["flags_status"].(map[string]any)["direct_sanctions"]; st != "found" {
		t.Errorf("flags_status.direct_sanctions = %v", st)
	}

	// Markdown: beside the score, after the own-label line, and under the flag.
	own, listed := "Own label of the address (only its sanctions listing, the next line, is part of the score; the rest covers the funds it received and sent): EXAMPLE PARTY (Sanctions).\n\n",
		"The address itself is on a sanctions list (own_listing 100.00 in the score): OFAC SDN as of 2026-10-16 (EXAMPLE PARTY, designated 2026-09-01); UK OFSI as of 2026-10-15.\n\n"
	if !strings.Contains(md, own+listed) {
		t.Errorf("markdown:\n%s\nwant\n%s", md, own+listed)
	}
	if want := "## Score: 100.0 / 100 (high)\n\nscore = max(received 45.00, sent n/a, direct_floor 0.00, own_listing 100.00) = 100.0\n\n"; !strings.Contains(md, want) {
		t.Errorf("markdown:\n%s\nwant\n%s", md, want)
	}
	if s, l, e := strings.Index(md, "## Score"), strings.Index(md, listed), strings.Index(md, "## Exposure"); s < 0 || l < s || e < l {
		t.Errorf("the line is not in the score section: %d, %d, %d", s, l, e)
	}
	flagLines := "- direct sanctions: found (Sanctions (self))\n" +
		"  - on the OFAC SDN list as of 2026-10-16: the address itself, EXAMPLE PARTY, designated 2026-09-01 (own_listing in the score)\n" +
		"  - on the UK OFSI list as of 2026-10-15: the address itself (own_listing in the score)\n" +
		"- risky dust: not_found\n"
	if !strings.Contains(md, flagLines) {
		t.Errorf("markdown:\n%s\nwant\n%s", md, flagLines)
	}
	// CSV: the status names the flag and the list.
	if want := "flags found: direct_sanctions; the address itself is on a sanctions list (OFAC SDN, UK OFSI), own_listing 100 in the score"; !strings.Contains(doc, want) {
		t.Errorf("csv:\n%s\nwant %q", doc, want)
	}
	if strings.Contains(md+doc, "<nil>") || strings.Contains(md+doc, "%!") {
		t.Errorf("an empty value is printed:\n%s\n%s", md, doc)
	}

	// A listed counterparty beside it: two flags, the address itself first; each
	// has its own term of the score.
	out, md, doc = run(ofacSeven[0], nil)
	fs := flagsOf(out, "direct_sanctions")
	if len(fs) != 2 || fs[0]["detail"].(map[string]any)["direction"] != "self" || fs[1]["detail"].(map[string]any)["counterparty"] != ofacSeven[0] {
		t.Errorf("flags: %v", fs)
	}
	if sc := out["score"].(map[string]any); sc["value"] != float64(100) || sc["own_listing"] != float64(100) || sc["direct_floor_from"].(map[string]any)["counterparty"] != ofacSeven[0] {
		t.Errorf("score: %v", sc)
	}
	if !strings.Contains(md, "found (Sanctions, 4000.000000 (received); also the address itself)") || !strings.Contains(md, "`"+ofacSeven[0]+"`, ANOTHER PARTY") || !strings.Contains(doc, "the address itself is on a sanctions list") {
		t.Errorf("markdown:\n%s\ncsv:\n%s", md, doc)
	}
	// Only a counterparty: nothing about the address itself. A label of the
	// address is not taken for a list.
	other := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", ofacSeven[0], "ANOTHER PARTY", ""))))
	chain := contactChain(ofacSeven[0])
	for i, rows := range []map[string][]map[string]any{nil, {at5Target: {ofacRow()}}} {
		tool := newTestToolWith(t, chain, &fakeLabels{rows: rows}, withLists(other))
		md, doc := markdownOf(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}), textOf(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}, "csv")
		if strings.Contains(md, "The address itself is on") || strings.Contains(md, "the address itself, ") || strings.Contains(doc, "the address itself is on") {
			t.Errorf("%v: a label of the address is taken for a list:\n%s\n%s", rows, md, doc)
		}
		if labelled := i == 1; strings.Contains(md, "also the address itself") != labelled || strings.Contains(doc, "address itself") != labelled {
			t.Errorf("%v:\n%s\n%s", rows, md, doc)
		}
	}

	// The flag does not depend on the direction or the view asked for.
	for _, p := range []map[string]any{{"direction": "received"}, {"view": "all"}} {
		o, _, _ := run(plainSender, p)
		selfFlag(t, o)
	}
	sentOnly := &fakeChain{assets: []map[string]any{usdtAssetRow("0", "4000000000", 0, 1)}, edges: []map[string]any{
		edgeRow("out", plainSender, "4000000000", "4000000000", "4000000000", 1, [4]string{"1", "1", "4000000000", "4000000000"}, "aa")}}
	st := newTestToolWith(t, sentOnly, &fakeLabels{}, withLists(path))
	selfFlag(t, decode(t, invokeReport(t, st, sentOnly, map[string]any{"chain": "tron", "address": at5Target, "direction": "sent"})))
}

// vendorSanctions is a sanctions label of a source that is no sanctions list.
func vendorSanctions() map[string]any {
	return labelOf("sanctioned-entity", "sanctioned-israel", "vendor-x")
}

// TestOwnSanctionsLabelFlag: a label of a direct sanctions type on the reported
// address itself raises the flag about it, without the lists and whatever the
// counterparties are. A label of a sanctions-list source sets the term of the
// score a published list does; any other stays outside the score.
func TestOwnSanctionsLabelFlag(t *testing.T) {
	run := func(rows []map[string]any, p map[string]any) (map[string]any, string, string) {
		chain := contactChain(plainSender)
		tool := newTestToolWith(t, chain, &fakeLabels{rows: map[string][]map[string]any{at5Target: rows}}, func(*MethodConfig) {})
		q := func() map[string]any {
			o := map[string]any{"chain": "tron", "address": at5Target}
			for k, v := range p {
				o[k] = v
			}
			return o
		}
		return decode(t, invokeReport(t, tool, chain, q())), textOf(t, tool, chain, q(), "markdown"), textOf(t, tool, chain, q(), "csv")
	}
	out, md, doc := run([]map[string]any{ofacRow(), labelOf("cex-hot-wallet", "okx-hot-8", srcVerified)}, nil)
	f := selfFlag(t, out)
	if f == nil {
		return
	}
	want := map[string]any{"address": at5Target, "direction": "self", "entity": "example-party", "entity_type": "Sanctions",
		"label_value": "sanctioned-by-ofac-example-party", "label_source": "ofac", "label_source_class": "sanctions-list", "label_recorded_at": "2026-09-16 00:00:00",
		"list_labels": []any{map[string]any{"label_value": "sanctioned-by-ofac-example-party", "label_source": "ofac", "label_recorded_at": "2026-09-16 00:00:00"}},
		"note":        "the reported address itself carries this label of a sanctions list; it sets own_listing in the score and is not part of the direct floor or the attribution, which cover the funds it received and sent"}
	if d := f["detail"].(map[string]any); !reflect.DeepEqual(d, want) {
		t.Errorf("detail = %v\nwant     %v", d, want)
	}
	if ev, ok := f["evidence_txs"].([]any); !ok || len(ev) != 0 {
		t.Errorf("evidence_txs = %v, want an empty list", f["evidence_txs"])
	}
	if sc := out["score"].(map[string]any); sc["value"] != float64(100) || sc["own_listing"] != float64(100) || sc["received_score"] != float64(45) ||
		sc["direct_floor"] != float64(0) || sc["formula"] != formulaListed {
		t.Errorf("score: %v", sc)
	}
	if st := out["at_a_glance"].(map[string]any)["flags_status"].(map[string]any)["direct_sanctions"]; st != "found" {
		t.Errorf("flags_status.direct_sanctions = %v", st)
	}
	if out["exposure"] != noExposureFlagged {
		t.Errorf("exposure = %v", out["exposure"])
	}
	if want := "- direct sanctions: found (Sanctions (self))\n" +
		"  - the address itself: the label sanctioned-by-ofac-example-party (sanctions-list), recorded 2026-09-16 00:00:00 (own_listing in the score)\n" +
		"- risky dust: not_found\n"; !strings.Contains(md, want) {
		t.Errorf("markdown:\n%s\nwant\n%s", md, want)
	}
	if want := "score = max(received 45.00, sent n/a, direct_floor 0.00, own_listing 100.00) = 100.0\n\n" +
		"Own label of the address (only its sanctions listing, the next line, is part of the score; the rest covers the funds it received and sent): example-party (Sanctions); also Exchange (licence unknown).\n\n" +
		"The address itself carries a label of a sanctions list (own_listing 100.00 in the score): sanctioned-by-ofac-example-party, recorded 2026-09-16 00:00:00.\n\n"; !strings.Contains(md, want) {
		t.Errorf("markdown:\n%s\nwant\n%s", md, want)
	}
	if want := "flags found: direct_sanctions; the address itself carries a Sanctions label (sanctions-list), own_listing 100 in the score"; !strings.Contains(doc, want) {
		t.Errorf("csv:\n%s\nwant %q", doc, want)
	}

	// Of a source that is no sanctions list: the flag, outside the score.
	for _, src := range []struct{ source, class string }{{"vendor-x", "vendor"}, {"bitcoinabuse", "community"}, {srcVerified, "curated"}, {"cex-heuristic", "heuristic"}} {
		out, md, doc := run([]map[string]any{labelOf("sanctioned-entity", "sanctioned-israel", src.source)}, nil)
		f := selfFlag(t, out)
		if f == nil {
			continue
		}
		d := f["detail"].(map[string]any)
		if d["label_source_class"] != src.class || d["note"] != "the reported address itself carries this label; it is not part of the score, the direct floor or the attribution, which cover the funds it received and sent" {
			t.Errorf("%s: detail %v", src.source, d)
		}
		if sc := out["score"].(map[string]any); sc["value"] != float64(45) || sc["own_listing"] != nil || sc["formula"] != formulaText {
			t.Errorf("%s: score %v", src.source, sc)
		}
		if !strings.Contains(md, "the label sanctioned-israel ("+src.class+"), recorded 2026-05-01 00:00:00 (not part of the score)\n") ||
			!strings.Contains(md, "Own label of the address (not part of the score, which covers the funds it received and sent): ") || strings.Contains(md+doc, "own_listing") {
			t.Errorf("%s: markdown\n%s", src.source, md)
		}
		if want := "the address itself carries a Sanctions label (" + src.class + "), not part of the score"; !strings.Contains(doc, want) {
			t.Errorf("%s: csv\n%s", src.source, doc)
		}
	}
	// The other direct sanctions type of such a source.
	out, md, _ = run([]map[string]any{labelOf("terrorist", "terrorist-example", "vendor-x")}, nil)
	if f := selfFlag(t, out); f != nil && f["detail"].(map[string]any)["entity_type"] != "Terrorism Financing" {
		t.Errorf("detail %v", f["detail"])
	}
	if sc := out["score"].(map[string]any); sc["value"] != float64(45) || sc["own_listing"] != nil || !strings.Contains(md, "found (Terrorism Financing (self))") {
		t.Errorf("score %v\n%s", sc, md)
	}
	// The row that scores is the one the flag names.
	seizure := labelOf("sanctioned-entity", "israeli-seizure-order-aso-1", "israel-nbctf")
	out, md, _ = run([]map[string]any{vendorSanctions(), seizure}, nil)
	if f := selfFlag(t, out); f != nil {
		if d := f["detail"].(map[string]any); d["entity_type"] != "Terrorism Financing" || d["label_source"] != "israel-nbctf" {
			t.Errorf("detail %v", d)
		}
	}
	if sc := out["score"].(map[string]any); sc["own_listing"] != float64(100) || !strings.Contains(md, "(own_listing 100.00 in the score): israeli-seizure-order-aso-1") {
		t.Errorf("score %v\n%s", sc, md)
	}
	// Of two such rows the one that weighs more under the weights in force.
	for _, c := range []struct {
		weights    map[string]any
		want       string
		own, value float64
	}{
		{map[string]any{}, "Sanctions", 100, 100},
		{map[string]any{"Sanctions": map[string]any{"weight": 0}}, "Terrorism Financing", 100, 100},
		{map[string]any{"Terrorism Financing": map[string]any{"weight": 0}}, "Sanctions", 100, 100},
		{map[string]any{"Sanctions": map[string]any{"weight": 0}, "Terrorism Financing": map[string]any{"weight": 60, "receiving": "None"}}, "Terrorism Financing", 60, 60},
	} {
		chain := contactChain(plainSender)
		tool := newTestToolWith(t, chain, &fakeLabels{rows: map[string][]map[string]any{at5Target: {seizure, ofacRow()}}}, func(*MethodConfig) {})
		rep, err := tool.run(context.Background(), map[string]any{"chain": "tron", "address": at5Target, "format": "json", "weights": c.weights})
		if err != nil {
			t.Fatal(err)
		}
		o := decode(t, rep)
		if sc := o["score"].(map[string]any); sc["own_listing"] != c.own || sc["value"] != c.value {
			t.Errorf("%v: score %v", c.weights, sc)
		}
		if f := selfFlag(t, o); f != nil && f["detail"].(map[string]any)["entity_type"] != c.want {
			t.Errorf("%v: detail %v", c.weights, f["detail"])
		}
	}

	// The other direct sanctions type, and the rows that are of none.
	out, md, _ = run([]map[string]any{labelOf("sanctioned-entity", "israeli-seizure-order-aso-1", "israel-nbctf")}, nil)
	if f := selfFlag(t, out); f != nil && f["detail"].(map[string]any)["entity_type"] != "Terrorism Financing" {
		t.Errorf("detail = %v", f["detail"])
	}
	if !strings.Contains(md, "found (Terrorism Financing (self))") {
		t.Errorf("markdown:\n%s", md)
	}
	for _, rows := range [][]map[string]any{nil, vendorRows(), {labelOf("cex-hot-wallet", "okx-hot-8", srcVerified)},
		{labelOf("sanctioned-entity", "sanctioned-entity-okx", "ofac")}, {labelOf("mixer", "tornado-cash", "ofac")}, {labelOf("scam", "scam-x", "ofac")}} {
		out, md, doc := run(rows, nil)
		if fs := flagsOf(out, "direct_sanctions"); len(fs) != 0 || strings.Contains(md+doc, "address itself") || strings.Contains(md, "direct sanctions: found") {
			t.Errorf("%v: flags %v\n%s", rows, fs, md)
		}
		if sc := out["score"].(map[string]any); sc["value"] != float64(45) || sc["own_listing"] != nil {
			t.Errorf("%v: score %v", rows, sc)
		}
	}
	// Beside sanctioned counterparties the headline keeps what it says of them:
	// the amount and the direction of the first, and how many more.
	two := contactChain(plainSender)
	two.edges = []map[string]any{
		edgeRow("in", plainSender, "4000000000", "4000000000", "3000000000", 2, [4]string{"2", "3", "5000000000", "5000000000"}, "aa"),
		edgeRow("in", ofacSeven[0], "1000000000", "1000000000", "1000000000", 1, [4]string{"2", "3", "5000000000", "5000000000"}, "bb")}
	two.assets = []map[string]any{usdtAssetRow("5000000000", "0", 3, 0)}
	headline := func(rows map[string][]map[string]any) string {
		tool := newTestToolWith(t, two, &fakeLabels{rows: rows}, func(*MethodConfig) {})
		for _, l := range strings.Split(markdownOf(t, tool, two, map[string]any{"chain": "tron", "address": at5Target}), "\n") {
			if strings.HasPrefix(l, "- direct sanctions: ") {
				return l
			}
		}
		return ""
	}
	one := map[string][]map[string]any{plainSender: {ofacRow()}}
	both := map[string][]map[string]any{plainSender: {ofacRow()}, ofacSeven[0]: {ofacRow()}}
	for _, c := range []struct {
		rows map[string][]map[string]any
		want string
	}{
		{one, "- direct sanctions: found (Sanctions, 4000.000000 (received))"},
		{both, "- direct sanctions: found (Sanctions, 4000.000000 (received) +1 more)"},
	} {
		if got := headline(c.rows); got != c.want {
			t.Errorf("headline %q, want %q", got, c.want)
		}
		c.rows[at5Target] = []map[string]any{ofacRow()}
		if got, want := headline(c.rows), strings.TrimSuffix(c.want, ")")+"; also the address itself)"; got != want {
			t.Errorf("headline %q, want %q", got, want)
		}
	}
	// The flag does not depend on the direction or the view asked for.
	for _, p := range []map[string]any{{"direction": "received"}, {"direction": "sent"}, {"view": "all"}} {
		o, _, _ := run([]map[string]any{ofacRow()}, p)
		selfFlag(t, o)
	}
	// The other chains.
	eth := ethEdges("2500", "in", ethPlain, "2000000000000000000", "2000000000000000000")()
	et := eqTool(t, eqFixture{chain: "ethereum", target: ethTarget}, eth, &fakeLabels{rows: map[string][]map[string]any{ethTarget: {ofacRow()}}}, func(*MethodConfig) {})
	selfFlag(t, decode(t, invokeReport(t, et, eth, map[string]any{"chain": "ethereum", "address": ethTarget})))
	btc := btcSampleChain()
	bt := eqTool(t, eqFixture{chain: "bitcoin", target: btcTarget}, btc, &fakeLabels{rows: map[string][]map[string]any{btcTarget: {ofacRow()}}}, func(*MethodConfig) {})
	selfFlag(t, decode(t, invokeReport(t, bt, btc, map[string]any{"chain": "bitcoin", "address": btcTarget})))

	// On a list too: one flag, the list's.
	path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", at5Target, "EXAMPLE PARTY", ""))))
	chain := contactChain(plainSender)
	tool := newTestToolWith(t, chain, &fakeLabels{rows: map[string][]map[string]any{at5Target: {ofacRow()}}}, withLists(path))
	if f := selfFlag(t, decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))); f != nil && f["detail"].(map[string]any)["list_source"] != "OFAC SDN" {
		t.Errorf("detail = %v", f["detail"])
	}
	if md := markdownOf(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}); strings.Count(md, "the address itself") != 1 || strings.Contains(md, "carries a label") {
		t.Errorf("markdown:\n%s", md)
	}
	if sc := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))["score"].(map[string]any); sc["own_listing"] != float64(100) || sc["value"] != float64(100) {
		t.Errorf("score %v", sc)
	}
	// On a list that the weights make 0, beside a label of another type: the label
	// sets the term and is named with the list.
	st := newTestToolWith(t, chain, &fakeLabels{rows: map[string][]map[string]any{at5Target: {seizure}}}, withLists(path))
	zero := func(format string) any {
		res, err := st.run(context.Background(), map[string]any{"chain": "tron", "address": at5Target, "format": format, "weights": map[string]any{"Sanctions": map[string]any{"weight": 0}}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	zo := decode(t, zero("json"))
	if sc := zo["score"].(map[string]any); sc["own_listing"] != float64(100) {
		t.Errorf("score %v", sc)
	}
	if f := selfFlag(t, zo); f != nil {
		if d := f["detail"].(map[string]any); d["entity_type"] != "Terrorism Financing" || d["list_source"] != "OFAC SDN" || d["label_value"] != "israeli-seizure-order-aso-1" || d["label_source"] != "israel-nbctf" {
			t.Errorf("detail %v", d)
		}
	}
	for _, want := range []string{
		"The address itself is on a sanctions list (own_listing 100.00 in the score): OFAC SDN as of 2026-10-16 (EXAMPLE PARTY); the label israeli-seizure-order-aso-1, recorded 2026-05-01 00:00:00.\n",
		"  - the address itself: the label israeli-seizure-order-aso-1 (sanctions-list), recorded 2026-05-01 00:00:00 (own_listing in the score)\n" +
			"  - on the OFAC SDN list as of 2026-10-16: the address itself, EXAMPLE PARTY (own_listing in the score)\n",
	} {
		if md := zero("markdown").(tools.TextResult).Text; !strings.Contains(md, want) {
			t.Errorf("markdown:\n%s\nwant\n%s", md, want)
		}
	}
	// Under the profile's own weights the list is enough, and alone named.
	if f := selfFlag(t, decode(t, invokeReport(t, st, chain, map[string]any{"chain": "tron", "address": at5Target}))); f != nil {
		if d := f["detail"].(map[string]any); d["entity_type"] != "Sanctions" || d["label_value"] != nil {
			t.Errorf("detail %v", d)
		}
	}
	// On a list beside a label that is no sanctions list's: the list scores.
	vt := newTestToolWith(t, chain, &fakeLabels{rows: map[string][]map[string]any{at5Target: {vendorSanctions()}}}, withLists(path))
	if sc := decode(t, invokeReport(t, vt, chain, map[string]any{"chain": "tron", "address": at5Target}))["score"].(map[string]any); sc["own_listing"] != float64(100) {
		t.Errorf("score %v", sc)
	}
}

// TestSanctionsListSelfScore: the term the address's own listing sets follows
// the weights in force, needs no flow, and is in no other report.
func TestSanctionsListSelfScore(t *testing.T) {
	path := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", at5Target, "EXAMPLE PARTY", ""))))
	score := func(chain *fakeChain, p map[string]any) map[string]any {
		tool := newTestToolWith(t, chain, &fakeLabels{}, withLists(path))
		q := map[string]any{"chain": "tron", "address": at5Target}
		for k, v := range p {
			q[k] = v
		}
		// The test tool declares no weights parameter.
		q["format"] = "json"
		rep, err := tool.run(context.Background(), q)
		if err != nil {
			t.Fatalf("run(%v): %v", q, err)
		}
		return decode(t, rep)["score"].(map[string]any)
	}
	for _, c := range []struct {
		name       string
		sanctions  map[string]any
		own, value float64
	}{
		{"the default profile", nil, 100, 100},
		{"a weight of 0", map[string]any{"weight": 0}, 0, 45},
		{"the higher of the two levels, sending", map[string]any{"receiving": "None", "sending": "Medium"}, 60, 60},
		{"the higher of the two levels, receiving", map[string]any{"receiving": "Medium", "sending": "None"}, 60, 60},
		{"below what the counterparties give", map[string]any{"weight": 30}, 30, 45},
	} {
		p := map[string]any{}
		if c.sanctions != nil {
			p["weights"] = map[string]any{"Sanctions": c.sanctions}
		}
		// The term is there, and 0 when the weights make it 0.
		if sc := score(contactChain(plainSender), p); sc["own_listing"] != c.own || sc["value"] != c.value {
			t.Errorf("%s: own_listing %v, value %v, want %v and %v", c.name, sc["own_listing"], sc["value"], c.own, c.value)
		}
	}
	// It is not about a transfer: the direction, the view and min_amount_usd do
	// not change it, and it stands without any scored flow.
	for _, p := range []map[string]any{{"direction": "sent"}, {"view": "all"}} {
		if sc := score(contactChain(plainSender), p); sc["own_listing"] != float64(100) || sc["value"] != float64(100) {
			t.Errorf("%v: %v", p, sc)
		}
	}
	small := &fakeChain{assets: []map[string]any{usdtAssetRow("50000000", "0", 1, 0)},
		edges: []map[string]any{edgeRow("in", plainSender, "50000000", "0", "50000000", 1, [4]string{"1", "1", "50000000", "0"}, "aa")}}
	if sc := score(small, nil); sc["own_listing"] != float64(100) || sc["value"] != float64(100) || sc["received_score"] != nil {
		t.Errorf("no scored flow: %v", sc)
	}
	tool := newTestToolWith(t, small, &fakeLabels{}, withLists(path))
	md := markdownOf(t, tool, small, map[string]any{"chain": "tron", "address": at5Target})
	for _, want := range []string{"## Score: 100.0 / 100 (high)", "- none: the score is the address's own listing (see above); no scored-flow shares apply\n",
		"All transfers are at or below min_amount_usd (100 USD), so no flow was scored — see flags."} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown:\n%s\nwant %q", md, want)
		}
	}
	// Beside a listed counterparty of another entity, each term stands.
	both := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", at5Target, "", ""), rowJSON("tron", ofacSeven[0], "", ""))))
	bc := contactChain(ofacSeven[0])
	bt := newTestToolWith(t, bc, &fakeLabels{}, withLists(both))
	sc := decode(t, invokeReport(t, bt, bc, map[string]any{"chain": "tron", "address": at5Target}))["score"].(map[string]any)
	if sc["own_listing"] != float64(100) || sc["direct_floor"] != float64(100) || sc["received_score"] != float64(100) || sc["value"] != float64(100) {
		t.Errorf("score: %v", sc)
	}

	// Every other report: no term, and today's formula and texts. A sanctions label
	// of a source that is no sanctions list does not set it.
	chain := contactChain(plainSender)
	other := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", ofacSeven[0], "ANOTHER PARTY", ""))))
	for _, mut := range []func(*MethodConfig){withLists(other), func(*MethodConfig) {}} {
		ot := newTestToolWith(t, chain, &fakeLabels{rows: map[string][]map[string]any{at5Target: {vendorSanctions()}}}, mut)
		o := decode(t, invokeReport(t, ot, chain, map[string]any{"chain": "tron", "address": at5Target}))["score"].(map[string]any)
		if _, ok := o["own_listing"]; ok || o["formula"] != formulaText || o["value"] != float64(45) {
			t.Errorf("score: %v", o)
		}
		if md := markdownOf(t, ot, chain, map[string]any{"chain": "tron", "address": at5Target}); !strings.Contains(md, "score = max(received 45.00, sent n/a, direct_floor 0.00) = 45.0\n") ||
			!strings.Contains(md, "Own label of the address (not part of the score, which covers the funds it received and sent): ") {
			t.Errorf("markdown:\n%s", md)
		}
	}
}

// TestSanctionsListIdentity: a report names the lists it was matched against,
// so two reports on different lists differ.
func TestSanctionsListIdentity(t *testing.T) {
	run := func(body string) (map[string]any, string) {
		path := writeLists(t, body)
		chain := contactChain(plainSender)
		tool := newTestToolWith(t, chain, &fakeLabels{}, withLists(path))
		p := decode(t, invokeReport(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target}))["params"].(map[string]any)
		checkNotesUserSafe(t, map[string]any{"params": p, "unnamed_connections": []any{}})
		md := markdownOf(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target})
		for _, text := range []string{fmt.Sprint(p), md} {
			if strings.Contains(text, filepath.Base(path)) || strings.Contains(text, filepath.Dir(path)) {
				t.Errorf("the report prints the file's path: %s", text)
			}
		}
		sum := sha256.Sum256([]byte(body))
		if !strings.Contains(md, "(data sha256 "+hex.EncodeToString(sum[:])[:12]+"): OFAC SDN as of 2026-10-16 (1 tron address)") {
			t.Errorf("the markdown does not name the list and its data: %s", md)
		}
		if !strings.Contains(md, "counts as one Sanctions label of a sanctions list") || !strings.Contains(md, "sets own_listing in the score") || strings.Contains(md, "does not change the score") {
			t.Errorf("the note does not say what a match does: %s", md)
		}
		ls, _ := p["sanctions_lists"].(map[string]any)
		return ls, body
	}
	one, body := run(fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", ofacSeven[0], "", ""))))
	two, _ := run(fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", ofacSeven[1], "", ""))))
	sum := sha256.Sum256([]byte(body))
	if one["sha256"] != hex.EncodeToString(sum[:]) {
		t.Errorf("sha256 = %v, want the file's", one["sha256"])
	}
	if one["sha256"] == nil || one["sha256"] == two["sha256"] {
		t.Errorf("two lists, one identity: %v, %v", one, two)
	}
}

// TestSanctionsListMarkdown: the human report lists each match under the flag,
// a bounded number of them.
func TestSanctionsListMarkdown(t *testing.T) {
	path := sevenFile(t)
	chain := contactChain(ofacSeven[0])
	tool := newTestToolWith(t, chain, &fakeLabels{}, withLists(path))
	md := markdownOf(t, tool, chain, map[string]any{"chain": "tron", "address": at5Target})
	want := "- direct sanctions: found (Sanctions, 4000.000000 (received))\n" +
		"  - on the OFAC SDN list as of 2026-10-16: `" + ofacSeven[0] + "`, EXAMPLE PARTY, designated 2026-09-01; received 4000.000000, 2 transfers from 2026-08-30 10:36:03 to 2026-09-08 08:00:03 (some before the designation date, some on or after it)\n" +
		"- risky dust: not_found\n"
	if !strings.Contains(md, want) {
		t.Errorf("markdown:\n%s\nwant\n%s", md, want)
	}

	// The other flags a listed address raises name the list too.
	dust := &fakeChain{assets: []map[string]any{usdtAssetRow("1000000", "0", 1, 0)},
		edges: []map[string]any{edgeRow("in", ofacSeven[0], "1000000", "0", "1000000", 1, [4]string{"1", "1", "1000000", "0"}, "aa")},
		other: []map[string]any{edgeRow("out", ofacSeven[1], "500", "500", "500", 9, [4]string{"1", "9", "500", "500"}, "ff")}}
	dt := newTestToolWith(t, dust, &fakeLabels{}, withLists(path))
	md = markdownOf(t, dt, dust, map[string]any{"chain": "tron", "address": at5Target})
	for _, want := range []string{
		"- risky dust: found (Sanctions, 1.000000 (received))\n" +
			"  - on the OFAC SDN list as of 2026-10-16: `" + ofacSeven[0] + "`, EXAMPLE PARTY, designated 2026-09-01; received 1.000000, 1 transfer\n",
		"- other-asset direct risk: found (Sanctions (sent))\n" +
			"  - on the OFAC SDN list as of 2026-10-16: `" + ofacSeven[1] + "`, EXAMPLE PARTY, designated 2026-09-01; sent, 9 transfers\n",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown:\n%s\nwant\n%s", md, want)
		}
	}
	if strings.Contains(md, "<nil>") {
		t.Errorf("an empty value is printed:\n%s", md)
	}

	// A long name stays short, as a label value does.
	long := writeLists(t, fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", ofacSeven[0], strings.Repeat("LONG NAME ", 300)+"END", ""), rowJSON("tron", at5Target, strings.Repeat("LONG NAME ", 300)+"END", ""))))
	lt := newTestToolWith(t, chain, &fakeLabels{}, withLists(long))
	for _, l := range strings.Split(markdownOf(t, lt, chain, map[string]any{"chain": "tron", "address": at5Target}), "\n") {
		if strings.Contains(l, "OFAC SDN") && strings.Contains(l, "LONG NAME") && len(l) > 600 {
			t.Errorf("a line of %d characters: %.200s", len(l), l)
		}
	}

	rep := &reportOut{Params: paramsOut{FlagsStatus: map[string]string{"direct_sanctions": "found"}}}
	for i := 0; i < 40; i++ {
		rep.Flags = append(rep.Flags, flagOut{Type: "direct_sanctions", Detail: map[string]any{"counterparty": ofacSeven[i%7], "direction": "received",
			"amount": "1", "transfers": int64(1), "first": "2026-08-30 10:36:03", "last": "2026-08-30 10:36:03", "sanctions_lists": []listMatch{{List: "OFAC SDN", AsOf: "2026-10-16"}}}})
	}
	var b strings.Builder
	writeFlagHeadlines(&b, rep)
	if n := strings.Count(b.String(), "on the OFAC SDN list"); n != markdownListCap {
		t.Errorf("%d list lines, want %d", n, markdownListCap)
	}
	if !strings.Contains(b.String(), fmt.Sprintf("and %d more", 40-markdownListCap)) {
		t.Errorf("the rest is not counted:\n%s", b.String())
	}

	// The times of a line: one transfer, and a counterparty without times.
	for _, c := range []struct {
		n           int64
		first, last string
		want        string
	}{
		{1, "2026-08-30 10:36:03", "2026-08-30 10:36:03", "; received 1, 1 transfer at 2026-08-30 10:36:03\n"},
		{1, "", "", "; received 1, 1 transfer\n"},
		{3, "", "", "; received 1, 3 transfers\n"},
	} {
		d := rep.Flags[0].Detail
		d["transfers"], d["first"], d["last"] = c.n, c.first, c.last
		var b strings.Builder
		writeListMatches(&b, rep.Flags[:1])
		if !strings.HasSuffix(b.String(), c.want) {
			t.Errorf("line %q, want it to end %q", b.String(), c.want)
		}
	}
}

// TestSanctionsListsKeyLoads: the key goes through the server's strict decoder;
// a relative path is read from the working directory of the process, as the
// server's other file inputs are, and a missing file leaves the tool loaded and
// refusing.
func TestSanctionsListsKeyLoads(t *testing.T) {
	ctx, err := testutils.ContextWithNewLogger()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/tool.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	with := strings.Replace(text, "labelsSource: labels-src\n", "labelsSource: labels-src\nsanctionsLists:\n  file: cfg/lists.json\n", 1)
	if with == text {
		t.Fatal("the fixture no longer holds the line this test edits")
	}
	_, _, _, toolCfgs, _, _, err := server.UnmarshalPrimitiveConfig(ctx, []byte(with))
	if err != nil {
		t.Fatalf("unable to unmarshal: %s", err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	want := filepath.Join(dir, "cfg", "lists.json")
	var logged, errs bytes.Buffer
	logger, err := log.NewStdLogger(&logged, &errs, "INFO")
	if err != nil {
		t.Fatal(err)
	}
	lctx := util.WithLogger(ctx, logger)
	// A missing file: the tool loads, the reason and the resolved path are
	// logged at ERROR.
	missing, err := toolCfgs["address_risk_report"].Initialize(lctx)
	if err != nil {
		t.Fatalf("a missing file refuses the start: %v", err)
	}
	if l := missing.(Tool).m.lists; l == nil || l.err == nil {
		t.Errorf("a missing file: %+v, want an error kept", l)
	}
	if s := errs.String(); !strings.Contains(s, "ERROR") || !strings.Contains(s, want) || !strings.Contains(s, "no such file") || strings.Count(s, want) != 1 {
		t.Errorf("the error log does not give the reason and the path once: %q", s)
	}
	if logged.Len() != 0 {
		t.Errorf("a missing file is logged as loaded: %q", logged.String())
	}
	errs.Reset()
	if err := os.Mkdir("cfg", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte(fileJSON(listJSON("OFAC SDN", "2026-10-16", rowJSON("tron", ofacSeven[0], "", "")))), 0o600); err != nil {
		t.Fatal(err)
	}
	tool, err := toolCfgs["address_risk_report"].Initialize(lctx)
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if l := tool.(Tool).m.lists; l == nil || len(l.match("tron", ofacSeven[0])) != 1 {
		t.Errorf("the list is not loaded: %+v", l)
	}
	if s := logged.String(); !strings.Contains(s, want) || !strings.Contains(s, "OFAC SDN as of 2026-10-16") || errs.Len() != 0 {
		t.Errorf("the start-up log does not name the file and the list: %q", s)
	}
	// Without the key nothing is read or logged.
	_, _, _, plain, _, _, err := server.UnmarshalPrimitiveConfig(ctx, []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	logged.Reset()
	if tool, err = plain["address_risk_report"].Initialize(lctx); err != nil || tool.(Tool).m.lists != nil || logged.Len()+errs.Len() != 0 {
		t.Errorf("without the key: %v, log %q", err, logged.String())
	}
}
