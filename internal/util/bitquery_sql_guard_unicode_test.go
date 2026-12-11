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
	"testing"
)

// The guard's whitespace is ASCII, the servers' is not. Measured 2026-12-11
// through staging: SELECT count() FROM numbers<U+00A0>(3) answered 3 on a 26.8
// gateway, the Hyperliquid server and trading (execute_sql), so did U+2003, and
// <U+00A0>SHOW CLUSTERS returned the cluster names on a 20.8 pool. A forbidden
// name followed by a Unicode space and `(`, or a SHOW after one, passed the
// checks. Every non-ASCII byte outside a literal, a comment or a quoted
// identifier now reads as a space.

func TestBitqueryRefuseSQLRefusesUnicodeWhitespace(t *testing.T) {
	cases := []string{
		"SELECT * FROM url\u00a0('http://a')",
		"SELECT * FROM remote\u2003('h', db.t)",
		"SELECT * FROM s3\u3000('https://b/k')",
		"SELECT * FROM file\u2028('x')",
		"SELECT * FROM url\ufeff('http://a')",
		"SELECT * FROM `url`\u00a0('http://a')",
	}
	for _, sql := range cases {
		if refusal := BitqueryRefuseSQL(sql); refusal == nil {
			t.Errorf("%q: not refused, want a table function refusal", sql)
		}
	}
}

func TestBitqueryRefuseCallerSQLRefusesUnicodeWhitespace(t *testing.T) {
	cases := []string{
		"\u00a0SHOW CLUSTERS",
		"\ufeffSHOW CLUSTER 'all_servers'",
		"\u2003\u2003SHOW PROCESSLIST",
		"SELECT * FROM merge\u00a0('system', 'clusters')",
		"SELECT * FROM loop\u3000('system', 'clusters')",
		"SELECT 1 FROM system\u00a0.\u00a0clusters",
		"SELECT 1 SETTINGS\u00a0max_threads = 1",
	}
	for _, sql := range cases {
		if refusal := BitqueryRefuseCallerSQL(sql); refusal == nil {
			t.Errorf("%q: not refused", sql)
		}
	}
}

func TestBitqueryRefuseCallerSQLAllowsNonASCIIData(t *testing.T) {
	cases := []string{
		"SELECT 'данные' AS s",
		"SELECT `сумма` FROM t",
		"SELECT \"сумма\" FROM t",
		"SELECT 1 AS ok -- комментарий url('x')",
		"SELECT 1 AS ok /* € */",
		"SELECT\u00a01 AS ok",
		"\u00a0SHOW TABLES",
		"SELECT count() FROM numbers\u00a0(3)",
	}
	for _, sql := range cases {
		if refusal := BitqueryRefuseCallerSQL(sql); refusal != nil {
			t.Errorf("%q: refused (%v), want allowed", sql, refusal)
		}
	}
}
