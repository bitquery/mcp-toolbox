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

// Bitquery-specific: refuse a statement that would make the SERVER reach
// outside itself — a table function such as url(), remote(), redis(), s3() or
// file(), or a per-query setting that carries a subquery (additional_table_filters,
// additional_result_filter). The raw-SQL tools accept any statement a caller
// writes, and the database users they run as are only `readonly`: readonly=2
// still allows a SELECT that fetches an arbitrary address through the server,
// and allows setting changes in the query. Seen in production (2026-08-09,
// 2026-10-07, BIT-16095): url() against internal cluster hosts and the cloud
// metadata address, redis() scans of internal IPs, url() with a third party's
// bearer token in the headers.
//
// This is a defence in depth in front of the database grants, not a
// replacement: the grants (REVOKE SOURCES ON *.*) stay the real boundary. The
// check is textual: string literals, comments and heredocs are removed and
// identifier quotes dropped, then a forbidden name followed by `(` — or a
// forbidden setting name — is a refusal. A name followed by `(` is always a
// call in ClickHouse SQL, so a column named `url` used as data (url, domain(url))
// is never a false positive. It errs toward refusing: a quoted identifier that
// hides an escape (`\x75rl`(…) reads as url(…) to the server) is refused
// outright rather than decoded.
package util

import (
	"fmt"
	"regexp"
	"strings"
)

// bitqueryForbiddenExact is every table function that reaches outside the
// server and must match as a whole name. Longest name first within a family so
// Go's leftmost-first alternation picks urlCluster over url, remoteSecure over
// remote, and so on. Benign table functions (numbers, values, generateRandom,
// dictionary, view, merge, input, format, null, zeros, loop, mergeTreeIndex)
// are not listed.
var bitqueryForbiddenExact = []string{
	// HTTP and cross-server reads
	"urlCluster", "url",
	"remoteSecure", "remote",
	"clusterAllReplicas", "cluster",
	// other databases
	"mysql", "postgresql", "redis", "mongodb", "sqlite", "odbc", "jdbc",
	"arrowFlight", "ytsaurus",
	// object stores without a growing variant family
	"oss", "cosn",
	// files and local processes
	"fileCluster", "file", "executablePool", "executable",
}

// bitqueryForbiddenPrefixes are families whose names keep gaining variants
// (icebergLocalCluster, deltaLakeS3Cluster, s3Cluster, azureBlobStorageCluster,
// hiveCluster, ...): any name that STARTS with one of these and is followed by
// `(` is refused, so a new variant needs no code change. None of ClickHouse's
// scalar functions starts with one of these and is called as a table function.
var bitqueryForbiddenPrefixes = []string{
	"s3", "gcs", "hdfs", "azureBlobStorage",
	"iceberg", "deltaLake", "hudi", "paimon", "hive",
}

// bitqueryWS is ClickHouse's whitespace between a function name and its `(`.
// Go's \s omits the vertical tab, which ClickHouse treats as whitespace, so it
// is listed explicitly.
const bitqueryWS = `[ \t\n\v\f\r]*`

// bitqueryForbiddenCall matches an exact forbidden name or a forbidden-prefix
// name followed by `(`, case-insensitively (ClickHouse resolves table functions
// case-insensitively).
var bitqueryForbiddenCall = regexp.MustCompile(
	`(?i)(\b(?:` + strings.Join(bitqueryForbiddenExact, "|") + `)|\b(?:` +
		strings.Join(bitqueryForbiddenPrefixes, "|") + `)\w*)` + bitqueryWS + `\(`)

// bitqueryForbiddenFamily names a matched forbidden table function in a refusal:
// an exact name as listed, a prefix family as prefix*. Never the caller's
// spelling: a prefix name takes any suffix, which can carry a token, and the
// refusal is logged.
func bitqueryForbiddenFamily(word string) string {
	for _, name := range bitqueryForbiddenExact {
		if strings.EqualFold(word, name) {
			return name
		}
	}
	lower := strings.ToLower(word)
	for _, prefix := range bitqueryForbiddenPrefixes {
		if strings.HasPrefix(lower, strings.ToLower(prefix)) {
			return prefix + "*"
		}
	}
	return "forbidden" // not reached: bitqueryForbiddenCall matched one of the lists
}

// bitqueryHasColumnInTableCall matches hasColumnInTable(), whose 4-to-6-argument
// form takes a remote host (and a user and password) as its first argument, so
// the server connects where the caller says. Nothing of ours calls it.
var bitqueryHasColumnInTableCall = regexp.MustCompile(`(?i)\bhasColumnInTable` + bitqueryWS + `\(`)

// bitqueryClientHeaderCall matches getClientHTTPHeader(), which returns the
// headers of the request that carries the statement, the source's credentials
// included. A server setting keeps it off today (measured 2026-12-14 on eth and
// trading); nothing of ours calls it.
var bitqueryClientHeaderCall = regexp.MustCompile(`(?i)\bgetClientHTTPHeader` + bitqueryWS + `\(`)

// bitqueryServerIdentityCall matches the scalar functions, aliases included,
// that return what the system.macros and system.clusters refusals withhold: the
// node's macros, host name, ports, shard and settings. Refused at every source,
// so in server-built statements too; nothing of ours calls them.
var bitqueryServerIdentityCall = regexp.MustCompile(`(?i)\b(getMacro|fqdn|fullHostName|hostName|tcpPort|getServerPort|getSetting|getServerSetting|getMergeTreeSetting|shardNum|shardCount|displayName|serverUUID)` + bitqueryWS + `\(`)

// bitqueryServerPathColumn matches the columns of system.tables (and
// system.databases) that hold the server's file paths. Nothing of ours reads them.
var bitqueryServerPathColumn = regexp.MustCompile(`(?i)\b(data_paths|metadata_path)\b`)

// bitqueryForbiddenSetting matches a per-query setting whose value is parsed as
// SQL (and so can carry a forbidden table function inside a string literal this
// check strips). None of our tools set either.
var bitqueryForbiddenSetting = regexp.MustCompile(`(?i)\b(additional_table_filters|additional_result_filter)\b`)

// bitquerySettingsClause matches the SETTINGS keyword that opens a per-query
// settings clause. It is used ONLY on a statement the caller wrote in full (see
// BitqueryRefuseCallerSQL), never on a server-built one: the server's own tools
// set SETTINGS and must keep working. ClickHouse parses SETTINGS as one
// contiguous keyword token — a comment inside it breaks the token, and a quoted
// identifier makes it a column name rather than the clause — so a word-boundary
// match on the stripped text (string literals and comments already removed)
// catches every real clause. A benign identifier such as my_settings or
// settings_v2 keeps the SETTINGS inside a longer word, so \b does not fire.
var bitquerySettingsClause = regexp.MustCompile(`(?i)\bsettings\b`)

// bitquerySystemIdent matches the identifier `system` as a whole word: the
// system database, or the SYSTEM statement keyword. It is used ONLY on a
// statement the caller wrote in full (see BitqueryRefuseCallerSQL). On the
// ClickHouse 20.8 servers every system table is readable without a grant and row
// policies cover only the logs: measured 2026-12-11, a caller's SELECT read
// system.clusters (hosts and the inter-server user), replicas, macros, disks,
// parts paths and stack_trace. Comments are already replaced by a space and
// identifier quotes dropped, so `system`/**/.`clusters` reads as system .clusters.
var bitquerySystemIdent = regexp.MustCompile(`(?i)\bsystem\b`)

// bitquerySystemTable matches the `.table` that follows `system`, with
// ClickHouse whitespace on both sides of the dot.
var bitquerySystemTable = regexp.MustCompile(`^` + bitqueryWS + `\.` + bitqueryWS + `([A-Za-z_][A-Za-z0-9_]*)`)

// bitqueryAllowedSystemTables are the system tables a caller may read: the schema
// tables the tools themselves query and their descriptions point to. Of
// system.tables only the schema columns: the definition columns are refused by
// bitqueryRefuseTableDefinition. system.one is the constant one-row table: it
// holds no server data, and the execute_sql callers that read only trading data
// name it (mcp-server _docs/execute-sql-routing.md, accounts A and B).
var bitqueryAllowedSystemTables = map[string]bool{
	"tables":                true,
	"columns":               true,
	"data_skipping_indices": true,
	"one":                   true,
}

// bitqueryTableDefinitionColumn matches the columns of system.tables that hold a
// table's definition. A definition can carry credentials: measured 2026-12-14 on
// the 20.8 servers, the DDL of four MySQL-engine tables held a MySQL login and
// password unmasked. Comments are gone and identifier quotes dropped in the
// stripped text, so `engine_full` reads as engine_full. view_definition is
// as_select under its information_schema.views name on the newer servers.
var bitqueryTableDefinitionColumn = regexp.MustCompile(`(?i)\b(create_table_query|engine_full|as_select|view_definition)\b`)

// bitquerySystemTablesRead matches a read of system.tables or
// information_schema.views, with ClickHouse whitespace around the dot.
var bitquerySystemTablesRead = regexp.MustCompile(`(?i)\b(system` + bitqueryWS + `\.` + bitqueryWS + `tables|information_schema` + bitqueryWS + `\.` + bitqueryWS + `views)\b`)

// bitqueryCountStar matches count(*), which counts rows and lists no column.
var bitqueryCountStar = regexp.MustCompile(`(?i)\bcount` + bitqueryWS + `\(` + bitqueryWS + `\*` + bitqueryWS + `\)`)

// bitqueryColumnsMatcher matches a COLUMNS('regex') matcher, whose regex sits in
// a string literal the check cannot read.
var bitqueryColumnsMatcher = regexp.MustCompile(`(?i)\bcolumns` + bitqueryWS + `\(`)

// bitqueryReadStatement matches the start of a read: SELECT, WITH, a
// parenthesised query, SHOW (its forms are checked separately), DESCRIBE, DESC,
// EXISTS or EXPLAIN. Every other statement is refused in caller SQL: measured
// 2026-12-14, the shared mcp user on a 20.8 server may run KILL QUERY, which
// reads system.processes without naming it and stops other payers' queries.
var bitqueryReadStatement = regexp.MustCompile(`(?i)^` + bitqueryWS + `(\(|(select|with|show|describe|desc|exists|explain)\b)`)

// bitqueryDatabaseArgCall matches a table function that takes a database name,
// which a caller can pass as a string literal ('system'), and literals are
// stripped before the check. merge() over the caller's own tables is refused
// with it; none of our tools hands such a call to a caller.
var bitqueryDatabaseArgCall = regexp.MustCompile(`(?i)\b(mergeTree\w*|merge|loop)` + bitqueryWS + `\(`)

// bitqueryShowStatement matches a statement that starts with SHOW. Most SHOW forms
// are rewritten by the server into a read of a system table without naming it:
// measured 2026-12-11 on a 20.8 server, SHOW CLUSTER 'name' returned the hosts,
// addresses and ports of system.clusters. bitqueryAllowedShow lists the forms a
// caller may run; the system database named in them is refused separately.
// SHOW CREATE is not among them: it returns a table's definition, which can
// carry credentials (see bitqueryTableDefinitionColumn).
var bitqueryShowStatement = regexp.MustCompile(`(?i)^` + bitqueryWS + `show\b`)

var bitqueryAllowedShow = regexp.MustCompile(`(?i)^` + bitqueryWS + `show[ \t\n\v\f\r]+((full|temporary|extended)[ \t\n\v\f\r]+)*(tables|databases|columns)\b`)

// BitqueryForbiddenTableFunction reports whether statement calls a forbidden
// table function and returns the name as the caller wrote it (without the
// parenthesis). It does not catch the setting vector or an escaped identifier;
// BitqueryRefuseSQL is the full check the sources call.
func BitqueryForbiddenTableFunction(statement string) (string, bool) {
	stripped, _, _, _ := bitqueryStripSQL(statement)
	m := bitqueryForbiddenCall.FindStringSubmatch(stripped)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// BitqueryRefuseSQL returns an agent error when statement reaches outside the
// server — a forbidden table function or hasColumnInTable(), a
// backslash-escaped quoted identifier (which could hide a forbidden name), a
// dollar-quoted token or a nested block comment (which hide what follows from
// the check), or a setting that carries a subquery — or reads what the server
// is, not its data (getClientHTTPHeader(), the node identity functions, the
// server's file paths), and nil otherwise. The sources call it before they
// send anything.
func BitqueryRefuseSQL(statement string) *AgentError {
	stripped, escapedIdent, dollarQuoted, nestedComment := bitqueryStripSQL(statement)
	if escapedIdent {
		// A quoted identifier that holds a backslash escape is refused whatever
		// follows: a textual check cannot safely reproduce ClickHouse's decoding,
		// and nothing of ours writes such a name.
		return bitqueryRefuse("an escaped identifier")
	}
	if dollarQuoted {
		// The stripper drops a $tag$ ... $tag$ heredoc as data, but the server does
		// not always read one: with no closing tag $a$ is a plain identifier (measured
		// 2026-12-11 on the 20.8, 26.8 and Hyperliquid servers: SELECT 1 AS $a$
		// answers {"$a$":1}), and a 20.8 server has no heredocs at all. What the
		// check skipped would run unchecked — SELECT 1 AS $a$ SETTINGS ... passed the
		// SETTINGS refusal — so the statement is refused. Nothing of ours writes one.
		return bitqueryRefuse("a dollar-quoted string ($...$)")
	}
	if nestedComment {
		// The 26.8 and Hyperliquid servers nest block comments and the 20.8
		// servers do not (measured 2026-12-14), so no one reading of
		// /* /* */ ... */ fits both: on a nesting server a quote after the inner
		// */ made the check read live code as a string literal. Nothing of ours
		// writes a block comment.
		return bitqueryRefuse("a nested block comment (/* inside /* */)")
	}
	if m := bitqueryForbiddenCall.FindStringSubmatch(stripped); m != nil {
		return BitqueryTableFunctionRefused(bitqueryForbiddenFamily(m[1]))
	}
	if bitqueryHasColumnInTableCall.MatchString(stripped) {
		return bitqueryRefuse("the function hasColumnInTable()")
	}
	if bitqueryClientHeaderCall.MatchString(stripped) {
		return bitqueryRefuse("the function getClientHTTPHeader()")
	}
	if bitqueryServerIdentityCall.MatchString(stripped) {
		return bitqueryRefuse("a server identity function (getMacro, fqdn, hostName, getSetting and the like)")
	}
	if bitqueryServerPathColumn.MatchString(stripped) {
		return bitqueryRefuse("the server file paths (data_paths, metadata_path)")
	}
	if m := bitqueryForbiddenSetting.FindStringSubmatch(stripped); m != nil {
		return bitqueryRefuse("the setting " + m[1])
	}
	return nil
}

// BitqueryRefuseCallerSQL is BitqueryRefuseSQL plus a refusal of any SETTINGS
// clause, for a statement whose whole text the CALLER wrote — the raw-SQL hatch
// tools, whose request body is substituted entirely from the caller's SQL
// parameter, and clickhouse-execute-sql, whose sql parameter is sent as it is
// (there the source's readonly=1 user refuses SETTINGS too; the check does not
// rely on it). The http sources run as a readonly=2 ClickHouse user, under which a
// SETTINGS clause in the statement can raise, or with `= 0` REMOVE, the limits
// the server relies on (max_execution_time, max_result_rows, max_memory_usage,
// max_threads, …). Because `= 0` means "no limit", capping or allowlisting
// values is a trap: the PRESENCE of the clause is refused, not a value. It is
// called only where the whole statement is caller text, so it never sees — and
// never refuses — the SETTINGS the server itself appends: the templated tools
// carry their SETTINGS in server-authored SQL text, and the address_risk_report
// engine builds and sends its own statements without going through a raw-SQL
// hatch. BitqueryRefuseSQL stays the check every statement runs through at the
// source, caller- and server-built alike, and carries no SETTINGS rule.
//
// It also refuses the system database in caller SQL, apart from system.tables,
// system.columns, system.data_skipping_indices and system.one
// (bitqueryRefuseSystemDatabase),
// a table's definition (bitqueryRefuseTableDefinition), and every statement
// that is not a read.
func BitqueryRefuseCallerSQL(statement string) *AgentError {
	if refusal := BitqueryRefuseSQL(statement); refusal != nil {
		return refusal
	}
	stripped, _, _, _ := bitqueryStripSQL(statement)
	if refusal := bitqueryRefuseSystemDatabase(stripped); refusal != nil {
		return refusal
	}
	if refusal := bitqueryRefuseTableDefinition(stripped); refusal != nil {
		return refusal
	}
	if bitquerySettingsClause.MatchString(stripped) {
		return bitqueryRefuse("a SETTINGS clause")
	}
	if !bitqueryReadStatement.MatchString(stripped) {
		return bitqueryRefuse("a statement other than SELECT, WITH, SHOW, DESCRIBE, EXISTS and EXPLAIN")
	}
	return nil
}

// bitqueryRefuseSystemDatabase refuses, in stripped caller SQL, every use of the
// identifier `system` other than `system.<allowed table>` (so SHOW TABLES FROM
// system, USE system, SYSTEM statements and loop(system, t) are refused too),
// every table function that takes a database name, and the SHOW forms that read
// a system table under another name.
func bitqueryRefuseSystemDatabase(stripped string) *AgentError {
	for _, loc := range bitquerySystemIdent.FindAllStringIndex(stripped, -1) {
		m := bitquerySystemTable.FindStringSubmatch(stripped[loc[1]:])
		if m == nil || !bitqueryAllowedSystemTables[strings.ToLower(m[1])] {
			return bitqueryRefuse("the system database (except system.tables, system.columns, system.data_skipping_indices and system.one)")
		}
	}
	if m := bitqueryDatabaseArgCall.FindStringSubmatch(stripped); m != nil {
		// name the family, never the caller's spelling: mergeTree\w* matches any
		// suffix, and the refusal is also logged
		name := "merge"
		switch lower := strings.ToLower(m[1]); {
		case lower == "loop":
			name = "loop"
		case strings.HasPrefix(lower, "mergetree"):
			name = "mergeTree*"
		}
		return BitqueryTableFunctionRefused(name)
	}
	if bitqueryShowStatement.MatchString(stripped) && !bitqueryAllowedShow.MatchString(stripped) {
		return bitqueryRefuse("a SHOW statement other than SHOW TABLES, SHOW DATABASES and SHOW COLUMNS")
	}
	return nil
}

// bitqueryRefuseTableDefinition refuses, in stripped caller SQL, the definition
// columns of system.tables and information_schema.views wherever they appear,
// and in a statement that reads either every way of selecting all its columns:
// *, t.*, tuple(*) and a COLUMNS() matcher. count(*) is not a column list and
// stays allowed; any other * in such a statement, a product included, is
// refused, as the check does not tell a product from a column list. Selecting the table alias itself as a tuple
// is not a third way: measured 2026-12-14, SELECT t FROM system.tables AS t is
// an unknown identifier on the 20.8, 26.8 and Hyperliquid servers.
func bitqueryRefuseTableDefinition(stripped string) *AgentError {
	if bitqueryTableDefinitionColumn.MatchString(stripped) {
		return bitqueryRefuse("a table definition (create_table_query, engine_full, as_select, view_definition)")
	}
	if bitquerySystemTablesRead.MatchString(stripped) {
		rest := bitqueryCountStar.ReplaceAllString(stripped, "count()")
		if strings.IndexByte(rest, '*') >= 0 || bitqueryColumnsMatcher.MatchString(rest) {
			return bitqueryRefuse("* or COLUMNS() in a statement that reads system.tables or information_schema.views (name the columns instead)")
		}
	}
	return nil
}

// BitqueryTableFunctionRefused is the caller-facing error for a refused table
// function: an agent error (the request was wrong, not the server), naming the
// function and nothing of the statement itself.
func BitqueryTableFunctionRefused(name string) *AgentError {
	return bitqueryRefuse("the table function " + name + "()")
}

// bitqueryRefuse builds the refusal message. what names only the forbidden
// construct, never any part of the statement (the log and ELK must not carry a
// caller's hosts or tokens).
func bitqueryRefuse(what string) *AgentError {
	return NewAgentError(fmt.Sprintf("invalid request: %s is not available through this tool; query the data tables of this database only", what), nil)
}

// bitqueryStripSQL returns statement with every string literal replaced by a
// space, comments removed, and quoted identifiers reduced to their name between
// two spaces (so `url`(...), "url"(...) and FROM`url`(...) read as url(...),
// while 'url(' in a literal does not). escapedIdent is true when a closed
// quoted identifier held a backslash: ClickHouse decodes `\x75rl` to url,
// which a textual check cannot safely reproduce, so the caller refuses the
// whole statement. It handles ClickHouse's
// lexical forms: '...' with \' and ” escapes, "..." and `...` identifiers with
// the same escapes, $tag$...$tag$ heredocs, -- and # line comments, and /* */
// block comments (unterminated forms run to the end of the text). dollarQuoted
// is true when the text outside literals, comments and quoted identifiers opens
// a $tag$ heredoc, which the server may read as an identifier instead; the
// caller refuses the statement. Every non-ASCII byte outside those forms is
// written as a space, so Unicode whitespace separates tokens as it does on the
// server. nestedComment is true when a block comment holds a /* before its
// first */ (an opener that overlaps that */, as in /*/, counts): a nesting
// server ends such a comment elsewhere, so the caller refuses the statement.
func bitqueryStripSQL(statement string) (stripped string, escapedIdent, dollarQuoted, nestedComment bool) {
	var b strings.Builder
	b.Grow(len(statement))
	s := statement
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\'':
			// string literal: drop it entirely
			i = bitquerySkipQuoted(s, i, c)
			b.WriteByte(' ')
		case c == '"' || c == '`':
			// quoted identifier: keep the name, drop the quotes
			end := bitquerySkipQuoted(s, i, c)
			if end-1 > i && s[end-1] == c {
				name := s[i+1 : end-1]
				if strings.IndexByte(name, '\\') >= 0 {
					// an escape could hide a forbidden name; the statement is refused
					escapedIdent = true
					b.WriteByte(' ')
				} else {
					// A quoted identifier is a token of its own on the server, so
					// FROM`url`( reads as FROM url(. Keep a space on both sides,
					// or the \b rules miss a name glued to a word.
					b.WriteByte(' ')
					b.WriteString(name)
					b.WriteByte(' ')
				}
			} else {
				// unterminated: ClickHouse rejects the statement; drop the rest
				b.WriteByte(' ')
			}
			i = end
		case c == '$':
			// $tag$ ... $tag$ heredoc (tag may be empty)
			if end, ok := bitquerySkipHeredoc(s, i); ok {
				dollarQuoted = true
				b.WriteByte(' ')
				i = end
				continue
			}
			b.WriteByte(c)
			i++
		case c == '-' && i+1 < len(s) && s[i+1] == '-', c == '#':
			// line comment
			nl := strings.IndexByte(s[i:], '\n')
			if nl < 0 {
				i = len(s)
			} else {
				i += nl
			}
			b.WriteByte(' ')
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			// block comment, to its first */; the text and the * of that */ must
			// hold no /*, which a nesting server reads as an inner opener
			end := strings.Index(s[i+2:], "*/")
			body := s[i+2:]
			if end >= 0 {
				body = s[i+2 : i+2+end+1]
			}
			if strings.Contains(body, "/*") {
				nestedComment = true
			}
			if end < 0 {
				i = len(s)
			} else {
				i += 2 + end + 2
			}
			b.WriteByte(' ')
		case c >= 0x80:
			// a byte of a non-ASCII character outside a literal, comment or quoted
			// identifier reads as a space: the servers skip Unicode whitespace
			// (U+00A0, U+2003, U+FEFF, … measured 2026-12-11), so url<U+00A0>( is a
			// call to them and must be one to the checks. A non-ASCII letter there
			// becomes a word boundary, which errs toward refusing.
			b.WriteByte(' ')
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), escapedIdent, dollarQuoted, nestedComment
}

// bitquerySkipQuoted returns the index just past the quoted token that starts
// at s[start] with quote q, honouring backslash escapes and doubled quotes. An
// unterminated token runs to the end of s.
func bitquerySkipQuoted(s string, start int, q byte) int {
	for i := start + 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++ // skip the escaped byte
		case q:
			if i+1 < len(s) && s[i+1] == q {
				i++ // doubled quote: part of the token
				continue
			}
			return i + 1
		}
	}
	return len(s)
}

// bitquerySkipHeredoc recognises $tag$...$tag$ at s[start] (tag = letters,
// digits, underscore, possibly empty) and returns the index past its closing
// delimiter. ok is false when s[start] does not open a heredoc.
func bitquerySkipHeredoc(s string, start int) (int, bool) {
	i := start + 1
	for i < len(s) && (s[i] == '_' || s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z') {
		i++
	}
	if i >= len(s) || s[i] != '$' {
		return 0, false
	}
	tag := s[start : i+1]
	end := strings.Index(s[i+1:], tag)
	if end < 0 {
		return len(s), true
	}
	return i + 1 + end + len(tag), true
}
