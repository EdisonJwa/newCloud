package store_test

// The ADR-0019 migration stays additive, checked without a database.
//
// The Project Owner's instruction is that no destructive migration starts before the ADR is
// approved, and the architect's constraint is narrower still: the prototype must not touch `nodes`
// or add foreign keys from legacy tables. Those are claims about a text file, so they can be checked
// on every run rather than only when somebody remembers to read the migration — and a `ALTER TABLE
// nodes ADD COLUMN namespace_id` added "just to get started" is exactly the change that would make
// the rest of the plan a cutover.
//
// This is a STATIC check. It does not prove the SQL applies; TestPGMigration0029UpgradesWithExistingData
// does that where a database exists.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestTeamSpacesMigrationIsAdditive pins the properties the ADR promises about migration 0029.
func TestTeamSpacesMigrationIsAdditive(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "migrations",
		"0029_team_spaces_namespaces.sql"))
	if err != nil {
		t.Fatalf("read migration 0029: %v", err)
	}
	// Comparisons are done on SQL with the comments removed, so prose explaining why something is
	// NOT done cannot be mistaken for the thing itself. The header of this migration says
	// "No team roots in nodes", and a naive substring search for "nodes" would fail on it.
	sql := stripSQLComments(string(body))
	if len(sql) < 500 {
		t.Fatalf("the migration body is %d bytes; the comment stripper probably ate it and this "+
			"check would pass vacuously", len(sql))
	}
	lower := strings.ToLower(sql)

	// 1. Nothing existing is altered. DROP/ALTER of a legacy table is the destructive change the
	//    instruction prohibits, and there is no reason for this migration to contain one.
	for _, forbidden := range []string{
		"alter table nodes",
		"alter table users",
		"alter table acl_entries",
		"alter table shares",
		"alter table lock_tokens",
		"alter table versions",
		"drop table",
		"drop column",
		"drop constraint",
	} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("migration 0029 contains %q. The prototype is additive: it creates its own "+
				"tables and changes nothing that exists.", forbidden)
		}
	}

	// 2. No foreign key FROM a legacy table. A references-clause on the legacy side would oblige
	//    every existing writer of that table to know about namespaces, which is the cutover.
	legacyRef := regexp.MustCompile(`(?s)create table[^;]*?references\s+(nodes|acl_entries|shares|lock_tokens|versions)\b`)
	if m := legacyRef.FindString(lower); m != "" {
		t.Fatalf("migration 0029 declares a reference to a legacy table: %q. The registry must not "+
			"be reachable from the node model until the cutover.", firstLine(m))
	}

	// 3. The two tables exist and nothing else is created. A third table appearing here would mean
	//    this migration grew into the cutover.
	created := regexp.MustCompile(`create table (?:if not exists )?(\w+)`).FindAllStringSubmatch(lower, -1)
	names := map[string]bool{}
	for _, m := range created {
		names[m[1]] = true
	}
	if !names["namespaces"] || !names["namespace_dirs"] {
		t.Fatalf("migration 0029 does not create both registry tables; found %v", names)
	}
	if len(names) != 2 {
		t.Fatalf("migration 0029 creates %d tables (%v); the prototype is exactly the registry and "+
			"its prototype topology", len(names), names)
	}

	// 4. The structural rules are in the SCHEMA, not only in Go. Each is asserted by name so a
	//    rewrite that drops one fails here with the rule it dropped.
	for _, required := range []struct {
		fragment string
		why      string
	}{
		{"match simple", "same-namespace parentage must be a composite FK under MATCH SIMPLE, so a " +
			"root needs no referenced row and a cross-namespace parent is a constraint violation"},
		{"foreign key (namespace_id, parent_id)", "the composite parent key is what makes parentage " +
			"namespace-scoped"},
		{"primary key (namespace_id, id)", "a directory id is only meaningful inside its namespace"},
		{"where parent_id is null and trashed_at is null", "at most one LIVE root per namespace, " +
			"with a trashed root freeing the slot as nodes_root_uniq does"},
		{"(kind = 'personal') = (personal_account_id is not null)", "the account reference is an " +
			"equality with the kind, not merely 'not both'"},
		{"check (state in ('active', 'archived', 'deletion-pending', 'managerless'))",
			"the four lifecycle states the ADR defines"},
	} {
		if !strings.Contains(collapseSpaces(lower), collapseSpaces(required.fragment)) {
			t.Fatalf("migration 0029 no longer contains %q.\nWhy it matters: %s",
				required.fragment, required.why)
		}
	}
}

// stripSQLComments removes `--` comments so a rule stated in prose is not read as a rule violated.
func stripSQLComments(sql string) string {
	var out []string
	for _, line := range strings.Split(sql, "\n") {
		// A `--` inside a quoted string would be mangled by this, and the migration has no such
		// string: every literal here is an identifier, a name in a CHECK or a constraint label.
		if i := strings.Index(line, "--"); i >= 0 {
			line = line[:i]
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// collapseSpaces reduces runs of whitespace to one space, so a fragment survives re-indentation.
func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// firstLine returns the first line of a multi-line match, for a readable failure message.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}
