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

// The table definition of a ClickHouse table can carry credentials: measured
// 2026-12-11 and 2026-12-14 on the 20.8 servers behind the raw-SQL hatches, the
// DDL of four MySQL-engine tables held a MySQL login and password unmasked, and
// system.tables (allowed to callers for the schema columns) and SHOW CREATE both
// returned it. BitqueryRefuseCallerSQL refuses the definition columns, every way
// of selecting all columns of system.tables, and SHOW CREATE.

func TestBitqueryRefuseCallerSQLRefusesTableDefinitionColumns(t *testing.T) {
	nbsp := string(rune(0x00a0))
	cases := []string{
		"SELECT create_table_query FROM system.tables WHERE database = 'spy'",
		"SELECT engine_full FROM system.tables",
		"SELECT name, as_select FROM system.tables",
		"SELECT ENGINE_FULL FROM system.tables",
		"SELECT `engine_full` FROM `system`.`tables`",
		`SELECT "create_table_query" FROM "system"."tables"`,
		"SELECT t.engine_full FROM system.tables AS t",
		"SELECT x FROM (SELECT engine_full AS x FROM system.tables)",
		"SELECT engine_full FROM system/**/.tables",
		"SELECT engine_full" + nbsp + "FROM system.tables",
		"SELECT length(create_table_query) FROM system.tables",
	}
	for _, sql := range cases {
		refusal := BitqueryRefuseCallerSQL(sql)
		if refusal == nil {
			t.Errorf("%q: not refused, want a table definition refusal", sql)
			continue
		}
		if refusal.Category() != CategoryAgent {
			t.Errorf("%q: refusal is %s, want %s", sql, refusal.Category(), CategoryAgent)
		}
		if msg := refusal.Error(); !strings.HasPrefix(msg, "invalid request: ") || !strings.Contains(msg, "table definition") {
			t.Errorf("%q: unexpected message %q", sql, msg)
		}
	}
}

// Every column of system.tables, the definition columns included, comes back
// from *, t.*, tuple(*) or a COLUMNS() matcher (whose regex sits in a string
// literal the check cannot read). In a statement that reads system.tables they
// are refused; count(*) is not a column list and stays allowed.
func TestBitqueryRefuseCallerSQLRefusesAllColumnsOfSystemTables(t *testing.T) {
	cases := []string{
		"SELECT * FROM system.tables",
		"select * from system.tables where database = 'spy'",
		"SELECT * FROM `system`.`tables`",
		"SELECT * FROM system . tables",
		"SELECT t.* FROM system.tables AS t",
		"SELECT system.tables.* FROM system.tables",
		"SELECT * EXCEPT (name) FROM system.tables",
		"SELECT tuple(*) FROM system.tables",
		"SELECT * FROM (SELECT * FROM system.tables)",
		"SELECT name FROM (SELECT * FROM system.tables)",
		"WITH x AS (SELECT * FROM system.tables) SELECT name FROM x",
		"SELECT name FROM eth_api.transfers_sender WHERE 0 UNION ALL SELECT * FROM system.tables",
		"SELECT COLUMNS('engine') FROM system.tables",
		"SELECT columns ('create') FROM system.tables",
		"SELECT t.COLUMNS('engine') FROM system.tables AS t",
		"SELECT COLUMNS(/* c */'engine') FROM system.tables",
		// a product in a statement that reads system.tables is refused too: the
		// check does not tell a product from a column list
		"SELECT name, total_rows * 2 FROM system.tables",
	}
	for _, sql := range cases {
		refusal := BitqueryRefuseCallerSQL(sql)
		if refusal == nil {
			t.Errorf("%q: not refused, want an all-columns refusal", sql)
			continue
		}
		if msg := refusal.Error(); !strings.Contains(msg, "system.tables") {
			t.Errorf("%q: unexpected message %q", sql, msg)
		}
	}
}

// SHOW CREATE returns the same definition as create_table_query.
func TestBitqueryRefuseCallerSQLRefusesShowCreate(t *testing.T) {
	nbsp := string(rune(0x00a0))
	cases := []string{
		"SHOW CREATE TABLE spy.blocks",
		"SHOW CREATE spy.blocks",
		"show create table eth_api.transfers_sender",
		"SHOW CREATE TEMPORARY TABLE t",
		"SHOW CREATE DICTIONARY d",
		"SHOW CREATE VIEW v",
		"SHOW CREATE DATABASE spy",
		"/* c */ SHOW CREATE TABLE t",
		"-- c\nSHOW CREATE TABLE t",
		"SHOW\tCREATE\nTABLE t",
		"SHOW/**/CREATE TABLE t",
		nbsp + "SHOW CREATE TABLE t",
		"SHOW" + nbsp + "CREATE TABLE t",
	}
	for _, sql := range cases {
		refusal := BitqueryRefuseCallerSQL(sql)
		if refusal == nil {
			t.Errorf("%q: not refused, want a SHOW refusal", sql)
			continue
		}
		if msg := refusal.Error(); !strings.Contains(msg, "SHOW statement") || strings.Contains(msg, "SHOW CREATE") {
			t.Errorf("%q: unexpected message %q", sql, msg)
		}
	}
}

func TestBitqueryRefuseCallerSQLAllowsSchemaColumnsOfSystemTables(t *testing.T) {
	cases := []string{
		// the columns the schema tools read
		"SELECT database, name, engine, sorting_key, partition_key, total_rows FROM system.tables WHERE database = 'bitcoin'",
		"SELECT name FROM system.tables WHERE engine = 'MySQL'",
		"SELECT count() FROM system.tables WHERE database = 'bitcoin'",
		"SELECT count(*) FROM system.tables",
		"SELECT count( * ) FROM system.tables",
		"SELECT COUNT(*) AS n FROM `system`.`tables` WHERE is_temporary = 0",
		// * where system.tables is not read
		"SELECT * FROM eth_api.transfers_sender LIMIT 1",
		"SELECT * FROM system.columns WHERE table = 'transfers'",
		"SELECT * FROM system.data_skipping_indices",
		// the constant one-row table, which execute_sql callers name (BIT-16683)
		"SELECT * FROM system.one",
		"SELECT dummy FROM `system`.`one`",
		"SELECT a * b FROM t",
		// the words in literals, comments and longer identifiers
		"SELECT name FROM system.tables WHERE comment = '*'",
		"SELECT name FROM system.tables /* SELECT * */",
		"SELECT name FROM system.tables -- *",
		"SELECT 'engine_full' AS s",
		"SELECT 1 -- create_table_query",
		"SELECT engine_full_x, my_as_select, create_table_query2 FROM t",
		"SELECT columns_count FROM t",
		// the schema SHOW forms and DESCRIBE
		"SHOW TABLES FROM eth_api",
		"SHOW COLUMNS FROM transfers_sender",
		"DESCRIBE TABLE eth_api.transfers_sender",
		"DESC eth_api.transfers_sender",
	}
	for _, sql := range cases {
		if refusal := BitqueryRefuseCallerSQL(sql); refusal != nil {
			t.Errorf("%q: refused (%v), want allowed", sql, refusal)
		}
	}
}

// The server's own statements go through BitqueryRefuseSQL, which leaves these
// rules to the caller check.
func TestBitqueryRefuseSQLLeavesTableDefinitionsToCallerCheck(t *testing.T) {
	for _, sql := range []string{
		"SELECT create_table_query FROM system.tables",
		"SELECT * FROM system.tables",
		"SHOW CREATE TABLE t",
	} {
		if refusal := BitqueryRefuseSQL(sql); refusal != nil {
			t.Errorf("%q: refused by the source check (%v), want only the caller check to refuse", sql, refusal)
		}
	}
}
