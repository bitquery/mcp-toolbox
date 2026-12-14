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

import "testing"

// ClickHouse ends a bare word at a backtick or a double quote, so FROM`system`
// reads as FROM system. Measured 2026-12-14 on staging through two raw-SQL
// hatches: SELECT dummy FROM`system`.`one` answered {"dummy":0} while the same
// statement with spaces was refused. The stripper must keep a word boundary on
// both sides of a quoted name, or every \b rule of the guard misses it.

func TestBitqueryRefuseSQLRefusesGluedQuotedNames(t *testing.T) {
	cases := []string{
		"SELECT * FROM`url`('http://169.254.169.254/latest/meta-data/', 'RawBLOB', 'x String')",
		`SELECT * FROM"url"('http://169.254.169.254/latest/meta-data/', 'RawBLOB', 'x String')`,
		"SELECT * FROM`s3`('http://169.254.169.254/x')",
		"SELECT * FROM`remote`('10.0.0.1', system.one)",
		"DESCRIBE TABLE`url`('http://169.254.169.254/x', 'RawBLOB', 'x String')",
		"SELECT`getMacro`('shard')",
		"SELECT 1 FROM t SETTINGS`additional_table_filters`= {'t': '1'}",
	}
	for _, sql := range cases {
		if BitqueryRefuseSQL(sql) == nil {
			t.Errorf("%q: not refused", sql)
		}
	}
}

func TestBitqueryRefuseCallerSQLRefusesGluedQuotedNames(t *testing.T) {
	cases := []string{
		"SELECT query, user, query_id FROM`system`.processes",
		"SELECT host_name FROM`system`.`clusters`",
		`SELECT host_name FROM"system"."clusters"`,
		"SELECT 1 AS `x`SETTINGS max_execution_time = 0",
		"SELECT count() FROM trading_rt.t SETTINGS`max_execution_time`= 0",
		"SHOW TABLES FROM`system`",
		"SELECT name,`engine_full`FROM`system`.tables",
		"SELECT * FROM`merge`('system', '^processes$')",
	}
	for _, sql := range cases {
		if BitqueryRefuseCallerSQL(sql) == nil {
			t.Errorf("%q: not refused", sql)
		}
	}
}

func TestBitqueryRefuseCallerSQLAllowsGluedQuotedNamesOfReads(t *testing.T) {
	cases := []string{
		"SELECT`Block_Date`FROM`trading_rt`.`trades_by_token_address` LIMIT 1",
		"SELECT dummy FROM`system`.`one`",
		`SELECT "name" FROM "system"."columns" WHERE "table" = 'dex_trades_v1'`,
	}
	for _, sql := range cases {
		if err := BitqueryRefuseCallerSQL(sql); err != nil {
			t.Errorf("%q: refused as %q, want allowed", sql, err.Error())
		}
	}
}
