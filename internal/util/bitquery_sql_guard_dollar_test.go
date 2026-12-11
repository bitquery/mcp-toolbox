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

package util

import (
	"strings"
	"testing"
)

// The stripper took $a$ for a heredoc and, with no closing $a$, dropped the rest
// of the statement, so nothing after it was checked. ClickHouse reads it as a
// plain identifier: measured 2026-12-11 through staging, SELECT 1 AS $a$ answered
// {"$a$":1} on the 20.8, 26.8 and Hyperliquid servers, and
// SELECT 1 AS $a$ SETTINGS max_threads = 1 passed the SETTINGS refusal and ran.
// A closed pair is not safer: a server without heredocs (20.8) reads it as two
// identifiers with live SQL between them. Every dollar-quoted token outside a
// literal, comment or quoted identifier is refused, by the source check.

func TestBitqueryRefuseSQLRefusesDollarQuoting(t *testing.T) {
	cases := []string{
		"SELECT 1 AS $a$",
		"SELECT 1 AS $A$ FROM t",
		"SELECT 1 AS $_1$",
		"SELECT 1 AS $a$ SETTINGS max_threads = 1",
		"SELECT 1 AS $a$, * FROM url('http://a')",
		"SELECT 1 AS $a$ FROM system.clusters",
		"SELECT 1 AS $a$ FROM system.clusters AS $a$",
		"SELECT $$ url('http://a') $$ AS s",
		"SELECT $heredoc$ remote('h', t) $heredoc$ AS s",
		"SELECT $$ url('http://a')",
	}
	for _, sql := range cases {
		for name, check := range map[string]func(string) *AgentError{
			"BitqueryRefuseSQL":       BitqueryRefuseSQL,
			"BitqueryRefuseCallerSQL": BitqueryRefuseCallerSQL,
		} {
			refusal := check(sql)
			if refusal == nil {
				t.Errorf("%s(%q): not refused, want a dollar-quoting refusal", name, sql)
				continue
			}
			if refusal.Category() != CategoryAgent {
				t.Errorf("%s(%q): refusal is %s, want %s", name, sql, refusal.Category(), CategoryAgent)
			}
			msg := refusal.Error()
			if !strings.HasPrefix(msg, "invalid request: ") || !strings.Contains(msg, "dollar-quoted") {
				t.Errorf("%s(%q): unexpected message %q", name, sql, msg)
			}
			for _, leak := range []string{"http", "heredoc", "clusters", "SELECT"} {
				if strings.Contains(msg, leak) {
					t.Errorf("%s(%q): message %q echoes the statement (%q)", name, sql, msg, leak)
				}
			}
		}
	}
}

func TestBitqueryRefuseSQLAllowsDollarInLiteralsAndComments(t *testing.T) {
	cases := []string{
		"SELECT '$a$' AS s",
		"SELECT 'x $$ y' AS s",
		"SELECT 1 -- $a$",
		"SELECT 1 /* $$ url('http://a') $$ */",
		"SELECT `$a$` FROM t",
		"SELECT count() FROM t WHERE match(addr, '^0x[0-9a-f]{40}$')",
		"SELECT JSONExtractString(j, '$.a') FROM t",
		"SELECT 1 AS $a",
	}
	for _, sql := range cases {
		if refusal := BitqueryRefuseCallerSQL(sql); refusal != nil {
			t.Errorf("%q: refused (%v), want allowed", sql, refusal)
		}
	}
}
