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

// The report as a CSV document (format csv): a header block of field,value
// lines, an empty line, and a table of eight columns with one row per connection
// and per unnamed address, in the order and with the figures of the json report.
// How many unnamed addresses it lists is its own (the parameter limit), and the
// rest are in one row. Each amount column adds up to that direction's connections
// and unattributed amount. The flags, cuts, notes and parameters are only in the
// other formats.

import (
	"encoding/csv"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"unicode"
)

// csvLimitDefault is how many unnamed addresses the document lists when the caller
// gives no limit, csvLimitMax the most a caller may ask for: every counterparty the
// direct view reads by default (counterparty_limit, per direction). The document is
// made to be a file, while the json report, with its unnamed_limit, is read by a
// model, so the two are limited apart. The default is a round number above the 581
// unnamed addresses of the reference document that keeps the widest rows a report
// gives at least 8 % under the 150,000 characters a chat client takes (TestCSVSize).
const (
	csvLimitDefault = 600
	csvLimitMax     = 10000
)

// csvText is a text cell that no spreadsheet runs as a formula. Labels and token
// symbols are written by others: a leading =, +, - or @ (full-width ones too) is
// put behind an apostrophe, at the start of the text and after a semicolon,
// which some locales split cells on; spaces and quotes before it do not hide it.
// A control character becomes a space, so a line of the document is one record.
// The amounts are written by formatUnits and are not text cells: a negative
// balance stays a number.
func csvText(s string) string {
	var b strings.Builder
	atStart := true
	for _, r := range s {
		if unicode.IsControl(r) {
			r = ' '
		}
		switch {
		case r == ';':
			atStart = true
		case r == '"' || unicode.IsSpace(r):
		default:
			if atStart && strings.ContainsRune("=+-@\uff1d\uff0b\uff0d\uff20", r) {
				b.WriteByte('\'')
			}
			atStart = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

// csvHops is a shortest path, empty when the direction has none.
func csvHops(h *int) string {
	if h == nil {
		return ""
	}
	return strconv.Itoa(*h)
}

// csvStatus says how far the report can be read: whether the search was cut,
// what it covered, and whether anything was labelled or scored at all (a score
// alone would read as a verdict). The flags are named here and detailed in the
// other formats.
func csvStatus(rep *reportOut) string {
	p := &rep.Params
	parts := []string{"complete", "view " + p.View}
	if !p.Complete {
		parts[0] = "partial"
	}
	if p.View == "all" {
		hops := "hops"
		if p.MaxHopsReached == 1 {
			hops = "hop"
		}
		parts[1] += fmt.Sprintf(", %d %s reached", p.MaxHopsReached, hops)
	}
	if p.Direction != "both" {
		parts = append(parts, "direction "+p.Direction)
	}
	noFlow := len(rep.Score.TopDrivers) == 0 && rep.Score.DirectFloor == 0
	switch {
	case rep.Exposure == "":
	case p.NoTransfersInWindow:
		parts = append(parts, rep.Exposure)
	case noFlow:
		parts = append(parts, emptyFlowReason(rep))
	case rep.Exposure == noExposureFlagged:
		// The flags follow below; the line itself points at a section this
		// document does not have.
		before, _, _ := strings.Cut(noExposureFlagged, " \u2014 ")
		parts = append(parts, before)
	default:
		parts = append(parts, rep.Exposure)
	}
	var flags []string
	for _, f := range flagOrder {
		if p.FlagsStatus[f.key] == "found" {
			flags = append(flags, f.key)
		}
	}
	if len(flags) > 0 {
		parts = append(parts, "flags found: "+strings.Join(flags, ", "))
	}
	if own := listNames(selfLists(rep)); own != "" {
		parts = append(parts, fmt.Sprintf("the address itself is on a sanctions list (%s), own_listing %g in the score", own, *rep.Score.OwnListing))
	}
	if d := ownSanctionsLabel(rep.Flags); d != nil {
		scored := "not part of the score"
		if rep.Score.OwnListing != nil {
			scored = fmt.Sprintf("own_listing %g in the score", *rep.Score.OwnListing)
		}
		parts = append(parts, fmt.Sprintf("the address itself carries a %v label (%v), %s", d["entity_type"], d["label_source_class"], scored))
	}
	return strings.Join(parts, "; ")
}

// csvPeriod is the window the figures cover.
func csvPeriod(p *paramsOut) string {
	if after := p.Window["after_time"]; after != "" {
		return after + " to " + p.DataAsOf + "; the balance is over the whole history to its end"
	}
	return "whole history to " + p.DataAsOf
}

// rawUnits reads back an amount written by formatUnits, as raw units.
func rawUnits(s string) *big.Int {
	v, ok := new(big.Int).SetString(strings.Replace(s, ".", "", 1), 10)
	if !ok {
		return new(big.Int)
	}
	return v
}

// otherUnattributed is the part of a direction's unattributed amount that is in
// no unnamed row: counterparties that were not looked up, and (view all) the
// small branches, the cycles and the burns.
func otherUnattributed(rep *reportOut, d direction) *big.Int {
	amount := func(recv, sent string) *big.Int {
		if d == received {
			return rawUnits(recv)
		}
		return rawUnits(sent)
	}
	rest := rawUnits(rep.Unattributed[d.String()])
	for _, u := range rep.UnnamedConnections {
		rest.Sub(rest, amount(u.Received, u.Sent))
	}
	if m := rep.UnnamedMore; m != nil {
		rest.Sub(rest, amount(m.Received, m.Sent))
	}
	if rest.Sign() < 0 {
		return new(big.Int)
	}
	return rest
}

// csvReport renders a report as a CSV document.
func csvReport(rep *reportOut) string {
	var b strings.Builder
	w := csv.NewWriter(&b)
	s := &rep.Summary
	asset := s.Asset.Symbol
	if asset == "" {
		asset = s.Asset.Asset
	}
	if asset == "" {
		// No report asset: a window with no transfer and no asset asked for
		// (noTransfers).
		asset = "any asset"
	}
	// The symbol names the columns; what identifies a token is its contract.
	identity := asset
	if s.Asset.Asset != "" && s.Asset.Asset != asset {
		identity = fmt.Sprintf("%s (%s)", asset, s.Asset.Asset)
	}
	in := func(column string) string { return csvText(column + ", " + asset) }
	txs := strconv.FormatInt(s.TxCount, 10)
	if s.Asset.TransfersCapped {
		txs = "at least " + txs
	}
	head := [][]string{
		{"Address", csvText(s.Address)},
		{"Owner", csvText(s.Labels.Owner)},
		{"Risk score, %", strconv.FormatFloat(rep.Score.Value, 'f', -1, 64)},
		{"Status", csvText(csvStatus(rep))},
		{"First activity", csvText(s.FirstActivity)},
		{"Last activity", csvText(s.LastActivity)},
		{in("Balance"), s.Balance},
		{in("Received"), s.Received},
		{in("Sent"), s.Sent},
	}
	// What the columns below do not hold of the two totals.
	for _, d := range []string{"received", "sent"} {
		if v := rep.BelowMinAmount[d]; nonZeroAmount(v) {
			head = append(head, []string{in(fmt.Sprintf("%s in transfers of %g USD or less", strings.ToUpper(d[:1])+d[1:], rep.Params.MinAmountUSD)), v})
		}
	}
	for _, line := range append(head, [][]string{
		{"Number of txs", txs},
		{"Period", csvText(csvPeriod(&rep.Params))},
		{"Asset", csvText(identity)},
	}...) {
		_ = w.Write(line) // a strings.Builder does not fail
	}
	w.Flush()
	b.WriteString("\n")

	row := func(entity, typ, subtype, recv string, recvHops *int, sent string, sentHops *int, evidence []string) {
		_ = w.Write([]string{csvText(entity), csvText(typ), csvText(subtype), recv, csvHops(recvHops), sent, csvHops(sentHops), csvText(firstOf(evidence))})
	}
	_ = w.Write([]string{"Entity", "Type", "Subtype", in("Received"), "Shortest path, hops", in("Sent"), "Shortest path, hops", "Evidence tx"})
	for _, c := range rep.Connections {
		subtype := c.Subtype
		if c.SameEntity {
			if subtype != "" {
				subtype += "; "
			}
			subtype += "Same entity (not scored)"
		}
		row(c.Entity, c.EntityType, subtype, c.Received, c.ReceivedHops, c.Sent, c.SentHops, c.EvidencePath)
	}
	// An unnamed address has no owner to name: its subtype is why its branch
	// ended there (view all).
	for _, u := range rep.UnnamedConnections {
		row(u.Address, "Unnamed", u.Cut, u.Received, u.ReceivedHops, u.Sent, u.SentHops, u.EvidencePath)
	}
	if m := rep.UnnamedMore; m != nil {
		row(fmt.Sprintf("and %d more", m.Addresses), "Unnamed", "Not listed", m.Received, nil, m.Sent, nil, nil)
	}
	recv, sent := otherUnattributed(rep, received), otherUnattributed(rep, sent)
	if recv.Sign() > 0 || sent.Sign() > 0 {
		row("Other unattributed", "Unattributed", "", formatUnits(recv, s.Asset.Decimals), nil, formatUnits(sent, s.Asset.Decimals), nil, nil)
	}
	w.Flush()
	return b.String()
}
