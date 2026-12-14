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

package clickhouse

// Bitquery: the sql parameter of clickhouse-execute-sql is the caller's whole
// statement, as the request body of a raw-SQL http hatch is, so it gets the same
// caller check (util.BitqueryRefuseCallerSQL) before anything reaches the source.
// Until BIT-16683 only the ClickHouse grants of the source's user stopped a
// SHOW CREATE, a SETTINGS clause or a statement other than a read here.

import (
	"context"
	"strings"
	"testing"

	"github.com/googleapis/mcp-toolbox/internal/sources"
	"github.com/googleapis/mcp-toolbox/internal/tools"
	"github.com/googleapis/mcp-toolbox/internal/util"
	"github.com/googleapis/mcp-toolbox/internal/util/parameters"
)

// bitqueryRecordingSource stands in for the ClickHouse source: it records every
// statement that reaches RunSQL and answers one row.
type bitqueryRecordingSource struct {
	sent []string
}

func (s *bitqueryRecordingSource) SourceType() string { return "clickhouse" }

func (s *bitqueryRecordingSource) ToConfig() sources.SourceConfig { return nil }

func (s *bitqueryRecordingSource) RunSQL(_ context.Context, statement string, _ parameters.ParamValues) (any, error) {
	s.sent = append(s.sent, statement)
	return []any{map[string]any{"x": 1}}, nil
}

func bitqueryExecuteSQLTool(t *testing.T) tools.Tool {
	t.Helper()
	tl, err := Config{
		ConfigBase: tools.ConfigBase{Name: "execute_sql", Description: "read-only SQL"},
		Type:       executeSQLType,
		Source:     "clickhouse-trading",
	}.Initialize(context.Background())
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	return tl
}

func TestBitqueryExecuteSQLRefusesCallerOnlyConstructs(t *testing.T) {
	tl := bitqueryExecuteSQLTool(t)
	src := &bitqueryRecordingSource{}

	// Each entry: the statement, and a fragment of it the refusal must not echo.
	refused := []struct{ sql, secret string }{
		{"SHOW CREATE TABLE trading_rt.dex_trades_v1", "dex_trades_v1"},
		{"SHOW GRANTS", "GRANTS"},
		{"SELECT 1 AS answer_marker SETTINGS max_threads = 1", "answer_marker"},
		{"select count() from trading_rt.dex_trades_v1 settings max_rows_to_read = 0", "dex_trades_v1"},
		{"KILL QUERY WHERE query_id = 'payer_marker' TEST", "payer_marker"},
		{"SELECT host_name FROM system.clusters", "host_name"},
		{"SELECT create_table_query FROM system.tables WHERE name = 'table_marker'", "table_marker"},
		{"SELECT * FROM system.tables WHERE database = 'db_marker'", "db_marker"},
		{"SELECT col_marker FROM system.ones", "col_marker"}, // only system.one itself is allowed
		{"INSERT INTO trading_rt.dex_trades_v1 VALUES (1)", "dex_trades_v1"},
		{"SELECT * FROM url('http://169.254.169.254/latest')", "169.254"}, // the caller check carries the source check
	}
	for _, c := range refused {
		_, err := tl.Invoke(context.Background(), src, parameters.ParamValues{{Name: "sql", Value: c.sql}}, "")
		if err == nil {
			t.Errorf("%q: not refused", c.sql)
			continue
		}
		if err.Category() != util.CategoryAgent {
			t.Errorf("%q: error category %v, want agent", c.sql, err.Category())
		}
		if strings.Contains(err.Error(), c.secret) {
			t.Errorf("%q: refusal %q echoes the statement", c.sql, err.Error())
		}
	}
	// Nothing reached the source: the refusal comes before RunSQL.
	if len(src.sent) != 0 {
		t.Fatalf("refused statements reached the source: %q", src.sent)
	}
}

func TestBitqueryExecuteSQLAllowsReads(t *testing.T) {
	tl := bitqueryExecuteSQLTool(t)

	allowed := []string{
		"SELECT 1",
		"SELECT count() FROM trading_rt.dex_trades_v1 WHERE Block_Date = today()",
		"WITH 1 AS x SELECT x",
		"SHOW TABLES FROM trading_rt",
		"DESCRIBE TABLE trading_rt.dex_trades_v1",
		"EXISTS TABLE trading_rt.dex_trades_v1",
		"EXPLAIN SELECT 1",
		"SELECT database, name, engine, sorting_key FROM system.tables WHERE database = 'trading_rt'",
		"SELECT name, type FROM system.columns WHERE table = 'dex_trades_v1'",
		"SELECT 1 AS x FROM system.one",
	}
	for _, sql := range allowed {
		src := &bitqueryRecordingSource{}
		if _, err := tl.Invoke(context.Background(), src, parameters.ParamValues{{Name: "sql", Value: sql}}, ""); err != nil {
			t.Errorf("%q: refused: %v", sql, err)
			continue
		}
		if len(src.sent) != 1 || src.sent[0] != sql {
			t.Errorf("%q: the source got %q, want the statement unchanged", sql, src.sent)
		}
	}
}
