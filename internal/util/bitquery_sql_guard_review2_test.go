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

// The node identity functions and their aliases are refused at every source,
// so execute_sql (whose statement goes through BitqueryRefuseSQL only) refuses
// them too. Nothing of ours calls them.
func TestBitqueryRefuseSQLRefusesServerIdentityFunctions(t *testing.T) {
	cases := []string{
		"SELECT getMacro('replica')",
		"SELECT fqdn()",
		"SELECT fullHostName()",
		"SELECT FULLHOSTNAME()",
		"SELECT hostName()",
		"SELECT hostname ()",
		"SELECT tcpPort()",
		"SELECT getServerPort('http_port')",
		"SELECT getSetting('max_memory_usage')",
		"SELECT getServerSetting('tcp_port')",
		"SELECT getMergeTreeSetting('index_granularity')",
		"SELECT shardNum(), shardCount()",
		"SELECT displayName()",
		"SELECT serverUUID()",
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
			if msg := refusal.Error(); !strings.Contains(msg, "server identity function") {
				t.Errorf("%s(%q): unexpected message %q", name, sql, msg)
			}
		}
	}
}

// getClientHTTPHeader returns the headers of the request that carries the
// statement, ours included (the source's credentials travel in one). It is off
// by a server setting today (measured 2026-12-14 on eth and trading; unknown on
// the 20.8 pools); a server that turns it on must not hand them to a caller.
func TestBitqueryRefuseSQLRefusesGetClientHTTPHeader(t *testing.T) {
	for _, sql := range []string{
		"SELECT getClientHTTPHeader('Authorization')",
		"SELECT GETCLIENTHTTPHEADER ('X-ClickHouse-Key')",
	} {
		for name, check := range map[string]func(string) *AgentError{
			"BitqueryRefuseSQL":       BitqueryRefuseSQL,
			"BitqueryRefuseCallerSQL": BitqueryRefuseCallerSQL,
		} {
			refusal := check(sql)
			if refusal == nil {
				t.Errorf("%s(%q): not refused", name, sql)
				continue
			}
			if msg := refusal.Error(); !strings.Contains(msg, "getClientHTTPHeader()") {
				t.Errorf("%s(%q): unexpected message %q", name, sql, msg)
			}
		}
	}
}

// The file paths of system.tables (and of system.databases, refused anyway) are
// refused at every source; nothing of ours reads them.
func TestBitqueryRefuseSQLRefusesServerPaths(t *testing.T) {
	for _, sql := range []string{
		"SELECT database, name, data_paths, metadata_path FROM system.tables",
		"SELECT `metadata_path` FROM system.tables",
		"SELECT arrayJoin(data_paths) AS p FROM system.tables",
	} {
		for name, check := range map[string]func(string) *AgentError{
			"BitqueryRefuseSQL":       BitqueryRefuseSQL,
			"BitqueryRefuseCallerSQL": BitqueryRefuseCallerSQL,
		} {
			refusal := check(sql)
			if refusal == nil {
				t.Errorf("%s(%q): not refused", name, sql)
				continue
			}
			if msg := refusal.Error(); !strings.Contains(msg, "server file paths") {
				t.Errorf("%s(%q): unexpected message %q", name, sql, msg)
			}
		}
	}
}

// information_schema.views.view_definition is as_select under another name on
// the newer servers (mcp gets Code 497 on it today, measured 2026-12-14).
func TestBitqueryRefuseCallerSQLRefusesViewDefinitions(t *testing.T) {
	for _, sql := range []string{
		"SELECT table_schema, table_name, view_definition FROM information_schema.views",
		"SELECT VIEW_DEFINITION FROM INFORMATION_SCHEMA.VIEWS",
		"SELECT * FROM information_schema.views",
		"SELECT * FROM INFORMATION_SCHEMA . VIEWS",
		"SELECT v.* FROM information_schema.views AS v",
	} {
		if refusal := BitqueryRefuseCallerSQL(sql); refusal == nil {
			t.Errorf("%q: not refused", sql)
		}
	}
}

func TestBitqueryRefuseSQLAllowsLookalikesOfIdentityAndPaths(t *testing.T) {
	for _, sql := range []string{
		"SELECT hostname, fullhostname, shard_num, data_path, metadata FROM t",
		"SELECT 'fullHostName()' AS s",
		"SELECT table_name FROM information_schema.tables",
		"SELECT count(*) FROM information_schema.columns",
		"SELECT name FROM system.tables WHERE database = 'bitcoin'",
	} {
		if refusal := BitqueryRefuseCallerSQL(sql); refusal != nil {
			t.Errorf("%q: refused (%v), want allowed", sql, refusal)
		}
	}
}
