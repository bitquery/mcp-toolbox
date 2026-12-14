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

// The ClickHouse 26.8 and Hyperliquid servers nest block comments, the 20.8
// servers do not (measured 2026-12-14: SELECT 1 AS a /* /* */ , 2 AS b */
// answers {"a":1} on eth and hyperliquid, a syntax error on btc). The stripper
// ends a comment at the first */, so on a nesting server a quote after the
// inner */ made it read live code as a string literal and every check missed
// it. No single reading fits both servers, so a /* inside a block comment is
// refused.
func TestBitqueryRefuseSQLRefusesNestedBlockComment(t *testing.T) {
	cases := []string{
		"SELECT * FROM numbers(1) /* /* */ ' */ , url('http://h/', RawBLOB, 'x String') -- '",
		"SELECT 1 /* /* */ */",
		"SELECT 1 /*/* */ */",
		"SELECT 1 /* a /* b */ c */ SETTINGS max_threads = 1",
		// the inner opener overlapping the first closer: /*/ opens a level on a
		// nesting server
		"SELECT 1 /* x /*/ ' */ */ , 2 -- '",
		"SELECT 1 /* path/to/*/",
		// unterminated
		"SELECT 1 /* /* ",
	}
	for _, sql := range cases {
		for name, check := range map[string]func(string) *AgentError{
			"BitqueryRefuseSQL":       BitqueryRefuseSQL,
			"BitqueryRefuseCallerSQL": BitqueryRefuseCallerSQL,
		} {
			refusal := check(sql)
			if refusal == nil {
				t.Errorf("%s(%q): not refused, want a nested comment refusal", name, sql)
				continue
			}
			if msg := refusal.Error(); !strings.Contains(msg, "nested block comment") {
				t.Errorf("%s(%q): unexpected message %q", name, sql, msg)
			}
		}
	}
}

func TestBitqueryRefuseSQLAllowsFlatBlockComments(t *testing.T) {
	cases := []string{
		"SELECT 1 /* a */ /* b */",
		"SELECT 1 /**/",
		"SELECT 1 /*/ x */",
		"SELECT 1 /* a * / b */",
		"SELECT 1 /* a */ * 2",
		"SELECT '/* /* */' AS s",
		"SELECT 1 -- /* /*",
		"SELECT `/*x/*` FROM t",
	}
	for _, sql := range cases {
		if refusal := BitqueryRefuseCallerSQL(sql); refusal != nil {
			t.Errorf("%q: refused (%v), want allowed", sql, refusal)
		}
	}
}

// A caller statement must be a read: on the 20.8 servers the shared mcp user
// may run KILL QUERY (measured 2026-12-14: KILL QUERY WHERE query_id = '…' TEST
// answers on btc), which reads system.processes without naming it and, without
// TEST, stops other payers' queries.
func TestBitqueryRefuseCallerSQLRefusesStatementsOtherThanReads(t *testing.T) {
	nbsp := string(rune(0x00a0))
	cases := []string{
		"KILL QUERY WHERE 1 TEST",
		"KILL QUERY WHERE 1",
		"kill query where query_id = 'x' SYNC",
		"/* c */ KILL QUERY WHERE 1",
		"-- c\nKILL QUERY WHERE 1",
		nbsp + "KILL QUERY WHERE 1",
		"KILL MUTATION WHERE 1 TEST",
		"SET max_threads = 1",
		"USE eth_api",
		"OPTIMIZE TABLE t",
		"CHECK TABLE t",
		"WATCH lv",
		"INSERT INTO t SELECT 1",
		"CREATE TABLE t (x UInt8) ENGINE = Memory",
		"ALTER TABLE t DELETE WHERE 1",
		"DROP TABLE t",
		"TRUNCATE TABLE t",
		"RENAME TABLE a TO b",
		"EXCHANGE TABLES a AND b",
		"BEGIN TRANSACTION",
		"GRANT SELECT ON *.* TO x",
	}
	for _, sql := range cases {
		refusal := BitqueryRefuseCallerSQL(sql)
		if refusal == nil {
			t.Errorf("%q: not refused, want a statement-type refusal", sql)
			continue
		}
		if refusal.Category() != CategoryAgent {
			t.Errorf("%q: refusal is %s, want %s", sql, refusal.Category(), CategoryAgent)
		}
		if msg := refusal.Error(); !strings.Contains(msg, "statement other than") {
			t.Errorf("%q: unexpected message %q", sql, msg)
		}
	}
}

func TestBitqueryRefuseCallerSQLAllowsReadStatements(t *testing.T) {
	nbsp := string(rune(0x00a0))
	cases := []string{
		"SELECT 1",
		"select 1",
		" \n\tSELECT 1",
		"/* c */ SELECT 1",
		"-- c\nSELECT 1",
		nbsp + "SELECT 1",
		"(SELECT 1) UNION ALL (SELECT 2)",
		"WITH 1 AS x SELECT x",
		"with t AS (SELECT 1 AS a) SELECT a FROM t",
		"DESCRIBE TABLE eth_api.transfers_sender",
		"DESC eth_api.transfers_sender",
		"EXISTS TABLE eth_api.transfers_sender",
		"EXPLAIN SELECT 1",
		"SHOW TABLES FROM eth_api",
		"SELECT killed, set_id, use_count FROM t",
	}
	for _, sql := range cases {
		if refusal := BitqueryRefuseCallerSQL(sql); refusal != nil {
			t.Errorf("%q: refused (%v), want allowed", sql, refusal)
		}
	}
}

// The refusal (also logged) names a prefix family, never the caller's word:
// s3\w* matches any suffix, which can carry a token.
func TestBitqueryRefuseSQLNamesForbiddenPrefixFamily(t *testing.T) {
	cases := map[string]string{
		"SELECT * FROM s3MyBearerTokenXYZ('x')":     "s3*()",
		"SELECT * FROM s3Cluster('c', 'https://b')": "s3*()",
		"SELECT * FROM S3('https://b')":             "s3*()",
		"SELECT * FROM hdfsSecret42('h')":           "hdfs*()",
		"SELECT * FROM icebergS3('x')":              "iceberg*()",
		"SELECT * FROM azureBlobStorageZ('x')":      "azureBlobStorage*()",
		// an exact name is named as listed
		"SELECT * FROM URL('http://a')":         "url()",
		"SELECT * FROM remoteSecure('h', d, t)": "remoteSecure()",
	}
	for sql, want := range cases {
		refusal := BitqueryRefuseSQL(sql)
		if refusal == nil {
			t.Errorf("%q: not refused", sql)
			continue
		}
		msg := refusal.Error()
		if !strings.Contains(msg, "the table function "+want) {
			t.Errorf("%q: message %q, want the name %s", sql, msg, want)
		}
		for _, leak := range []string{"MyBearerTokenXYZ", "Secret42", "Cluster", "S3(", "Z()"} {
			if strings.Contains(msg, leak) {
				t.Errorf("%q: message %q echoes the caller's word", sql, msg)
			}
		}
	}
}

// hasColumnInTable takes a remote host (with a user and password) as its first
// argument in its 4-to-6-argument form, so the server connects where the caller
// says. Nothing of ours calls it.
func TestBitqueryRefuseSQLRefusesHasColumnInTable(t *testing.T) {
	cases := []string{
		"SELECT hasColumnInTable('10.0.0.5:9000', 'default', '', 'system', 'clusters', 'host_name')",
		"SELECT HASCOLUMNINTABLE ('h', 'd', 't', 'c')",
		"SELECT `hasColumnInTable`('h', 'd', 't', 'c')",
		"SELECT hasColumnInTable/**/('d', 't', 'c')",
	}
	for _, sql := range cases {
		for name, check := range map[string]func(string) *AgentError{
			"BitqueryRefuseSQL":       BitqueryRefuseSQL,
			"BitqueryRefuseCallerSQL": BitqueryRefuseCallerSQL,
		} {
			refusal := check(sql)
			if refusal == nil {
				t.Errorf("%s(%q): not refused", name, sql)
				continue
			}
			if msg := refusal.Error(); !strings.Contains(msg, "hasColumnInTable()") {
				t.Errorf("%s(%q): unexpected message %q", name, sql, msg)
			}
		}
	}
}

// Scalar functions return what the system.macros and system.clusters refusals
// withhold: the node's macros, host name, ports and settings.
func TestBitqueryRefuseCallerSQLRefusesServerIdentityFunctions(t *testing.T) {
	cases := []string{
		"SELECT getMacro('replica')",
		"SELECT getMacro ('shard')",
		"SELECT fqdn()",
		"SELECT FQDN()",
		"SELECT hostName()",
		"SELECT hostname()",
		"SELECT tcpPort()",
		"SELECT getServerPort('http_port')",
		"SELECT getSetting('max_memory_usage')",
		"SELECT displayName()",
		"SELECT serverUUID()",
		"SELECT x FROM t WHERE y = `hostName`()",
	}
	for _, sql := range cases {
		refusal := BitqueryRefuseCallerSQL(sql)
		if refusal == nil {
			t.Errorf("%q: not refused", sql)
			continue
		}
		if msg := refusal.Error(); !strings.Contains(msg, "server identity function") {
			t.Errorf("%q: unexpected message %q", sql, msg)
		}
	}
	for _, sql := range []string{
		"SELECT hostname, host_name, fqdn_x FROM t",
		"SELECT 'getMacro(1)' AS s",
		"SELECT currentDatabase()",
	} {
		if refusal := BitqueryRefuseCallerSQL(sql); refusal != nil {
			t.Errorf("%q: refused (%v), want allowed", sql, refusal)
		}
	}
}
