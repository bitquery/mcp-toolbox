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

// On the ClickHouse 20.8 servers behind the raw-SQL hatches every system table
// is readable without a grant, and row policies cover only the logs. Measured
// 2026-12-11: system.clusters (hosts and the inter-server user), replicas,
// macros, disks, parts paths and stack_trace answered a caller's SELECT.
// BitqueryRefuseCallerSQL refuses the system database in caller SQL except the
// three schema tables the tools and their descriptions use.

func TestBitqueryRefuseCallerSQLRefusesSystemDatabase(t *testing.T) {
	cases := []string{
		"SELECT * FROM system.clusters",
		"select count() from SYSTEM.CLUSTERS",
		"SELECT host_name FROM system.clusters LIMIT 1",
		"SELECT * FROM system.replicas",
		"SELECT * FROM system.macros",
		"SELECT * FROM system.disks",
		"SELECT path FROM system.parts",
		"SELECT * FROM system.stack_trace",
		"SELECT * FROM system.dictionaries",
		"SELECT * FROM system.query_log",
		"SELECT * FROM system.processes",
		"SELECT * FROM system.settings",
		// whitespace and comments around the dot: the server reads all of these
		// as system.clusters
		"SELECT 1 FROM system . clusters",
		"SELECT 1 FROM system\t.\nclusters",
		"SELECT 1 FROM system/**/.clusters",
		"SELECT 1 FROM system./* c */clusters",
		"SELECT 1 FROM system -- c\n.clusters",
		"SELECT 1 FROM system # c\n. clusters",
		// quoted identifiers
		"SELECT 1 FROM `system`.`clusters`",
		`SELECT 1 FROM "system"."clusters"`,
		"SELECT 1 FROM `system` . `clusters`",
		// an allowed table next to a refused one
		"SELECT c.name FROM system.columns c JOIN system.clusters k ON 1",
		// inside a subquery or a view()
		"SELECT * FROM (SELECT * FROM system.processes)",
		"SELECT * FROM view(SELECT host_name FROM system.clusters)",
		// the database named without a dot
		"SHOW TABLES FROM system",
		"SHOW TABLES IN system",
		"SHOW CREATE DATABASE system",
		"USE system",
		"SYSTEM FLUSH LOGS",
		"SELECT * FROM loop(system, clusters)",
		// an allowed name as a prefix, and a separator ClickHouse does not read
		// as whitespace
		"SELECT 1 FROM system.tables_x",
		"SELECT 1 FROM system .clusters",
	}
	for _, sql := range cases {
		refusal := BitqueryRefuseCallerSQL(sql)
		if refusal == nil {
			t.Errorf("%q: not refused, want a system database refusal", sql)
			continue
		}
		if refusal.Category() != CategoryAgent {
			t.Errorf("%q: refusal is %s, want %s", sql, refusal.Category(), CategoryAgent)
		}
		if msg := refusal.Error(); !strings.HasPrefix(msg, "invalid request: ") {
			t.Errorf("%q: unexpected message %q", sql, msg)
		}
	}
}

// A table function that takes a database name can read the system database
// with the name in a string literal, which the textual check strips.
func TestBitqueryRefuseCallerSQLRefusesDatabaseArgumentTableFunctions(t *testing.T) {
	cases := []string{
		"SELECT * FROM merge('system', '^clusters$')",
		"SELECT * FROM merge ('system', 'clusters')",
		"SELECT * FROM merge(/* c */'system', 'clusters')",
		"SELECT * FROM MERGE('system', 'clusters')",
		"SELECT * FROM mergeTreeIndex('system', 'query_log')",
		"SELECT * FROM mergeTreeProjection('system', 'query_log', 'p')",
		"SELECT * FROM loop('system', 'clusters')",
	}
	for _, sql := range cases {
		refusal := BitqueryRefuseCallerSQL(sql)
		if refusal == nil {
			t.Errorf("%q: not refused, want a table function refusal", sql)
			continue
		}
		if msg := refusal.Error(); !strings.Contains(msg, "the table function ") {
			t.Errorf("%q: unexpected message %q", sql, msg)
		}
	}
}

// mergeTree*() matches any suffix the caller writes; the refusal (also logged)
// names the family, never the caller's word.
func TestBitqueryRefuseCallerSQLNamesDatabaseArgumentFamily(t *testing.T) {
	cases := map[string]string{
		"SELECT * FROM mergeTreeXsecret123('system', 't')": "mergeTree*()",
		"SELECT * FROM MERGE('system', 'clusters')":        "merge()",
		"SELECT * FROM Loop('system', 'clusters')":         "loop()",
	}
	for sql, want := range cases {
		refusal := BitqueryRefuseCallerSQL(sql)
		if refusal == nil {
			t.Errorf("%q: not refused", sql)
			continue
		}
		msg := refusal.Error()
		if !strings.Contains(msg, "the table function "+want) || strings.Contains(msg, "Xsecret123") {
			t.Errorf("%q: message %q, want the family name %s", sql, msg, want)
		}
	}
}

// A SHOW statement reads a system table without naming it: SHOW CLUSTER 'name'
// returned the hosts of system.clusters on a 20.8 server.
func TestBitqueryRefuseCallerSQLRefusesShowOfSystemTables(t *testing.T) {
	cases := []string{
		"SHOW CLUSTERS",
		"SHOW CLUSTER 'all_servers'",
		"show cluster 'all_servers'",
		"SHOW PROCESSLIST",
		"SHOW DICTIONARIES",
		"SHOW GRANTS",
		"SHOW USERS",
		"SHOW ACCESS",
		"SHOW FUNCTIONS LIKE 'url'",
		"/* c */ SHOW CLUSTERS",
		"-- c\nSHOW CLUSTERS",
		"\n\tSHOW\tCLUSTERS",
	}
	for _, sql := range cases {
		refusal := BitqueryRefuseCallerSQL(sql)
		if refusal == nil {
			t.Errorf("%q: not refused, want a SHOW refusal", sql)
			continue
		}
		if msg := refusal.Error(); !strings.Contains(msg, "SHOW statement") {
			t.Errorf("%q: unexpected message %q", sql, msg)
		}
	}
}

func TestBitqueryRefuseCallerSQLAllowsSchemaShow(t *testing.T) {
	cases := []string{
		"SHOW TABLES",
		"SHOW TABLES FROM eth_api",
		"show tables from eth_api like '%transfers%'",
		"SHOW DATABASES",
		"SHOW CREATE TABLE eth_api.transfers_sender",
		"SHOW FULL TABLES FROM eth_api",
		"SHOW COLUMNS FROM transfers_sender",
		"SELECT show_id, shows FROM t",
	}
	for _, sql := range cases {
		if refusal := BitqueryRefuseCallerSQL(sql); refusal != nil {
			t.Errorf("%q: refused (%v), want allowed", sql, refusal)
		}
	}
}

func TestBitqueryRefuseCallerSQLAllowsSchemaTablesAndLookalikes(t *testing.T) {
	cases := []string{
		// the three schema tables
		"SELECT name FROM system.tables WHERE database = currentDatabase()",
		"SELECT name, type FROM system.columns WHERE table = 'transfers'",
		"SELECT * FROM system.data_skipping_indices WHERE table = 'transfers'",
		"SELECT name FROM system . tables",
		"SELECT system.columns.name FROM system.columns",
		"SELECT name FROM `system`.`columns`",
		// the word inside literals, comments and longer identifiers
		"SELECT 'system.clusters' AS s",
		"SELECT * FROM t WHERE label = 'system'",
		"SELECT 1 -- system.clusters",
		"SELECT 1 /* SYSTEM FLUSH LOGS */",
		"SELECT ecosystem, system_id, my_system FROM t",
		"SELECT systems FROM t",
		// -Merge combinators and other merge-like names are not merge()
		"SELECT sumMerge(x), uniqMerge(y) FROM t",
		"SELECT * FROM t WHERE merged = 1",
		"SELECT count() FROM eth_api.transfers_sender",
	}
	for _, sql := range cases {
		if refusal := BitqueryRefuseCallerSQL(sql); refusal != nil {
			t.Errorf("%q: refused (%v), want allowed", sql, refusal)
		}
	}
}

// The rule is for caller-written SQL only: the server's own statements go through
// BitqueryRefuseSQL, which does not look at the system database.
func TestBitqueryRefuseSQLLeavesSystemDatabaseToCallerCheck(t *testing.T) {
	for _, sql := range []string{
		"SELECT name FROM system.parts WHERE active",
		"SELECT * FROM merge(currentDatabase(), '^transfers')",
	} {
		if refusal := BitqueryRefuseSQL(sql); refusal != nil {
			t.Errorf("%q: refused by the source check (%v), want only the caller check to refuse", sql, refusal)
		}
	}
}
