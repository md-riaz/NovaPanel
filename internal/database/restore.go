package database

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"novapanel/internal/exec"
	"novapanel/internal/validate"
)

var dumpCreateTable = regexp.MustCompile("(?is)CREATE\\s+TABLE\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?(?:`[^`]+`\\.)?`([^`]+)`")
var validRestoreTable = regexp.MustCompile(`^[A-Za-z0-9_$]{1,64}$`)

// ExpectedRestoreTables extracts the table identities that a mysqldump is
// expected to create. Identifiers are validated before they reach SQL.
func ExpectedRestoreTables(dump []byte) ([]string, error) {
	seen := map[string]bool{}
	for _, stmt := range topLevelRestoreStatements(string(dump)) {
		m := dumpCreateTable.FindStringSubmatch(stmt)
		if m == nil {
			continue
		}
		name := string(m[1])
		if !validRestoreTable.MatchString(name) {
			return nil, fmt.Errorf("unsafe table name in restore dump")
		}
		seen[name] = true
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, fmt.Errorf("restore dump contains no tables")
	}
	return out, nil
}

// topLevelRestoreStatements removes SQL comments and skips stored-program bodies.
func topLevelRestoreStatements(sql string) []string {
	var out []string
	var stmt strings.Builder
	quote, delimiter := byte(0), ";"
	routine, bodyDepth := false, 0
	for i := 0; i < len(sql); {
		if quote == 0 && strings.HasPrefix(strings.ToUpper(sql[i:]), "DELIMITER ") {
			j := strings.IndexByte(sql[i:], '\n')
			if j < 0 {
				break
			}
			delimiter = strings.TrimSpace(sql[i+10 : i+j])
			i += j + 1
			continue
		}
		if quote == 0 && strings.HasPrefix(sql[i:], "--") {
			if j := strings.IndexByte(sql[i:], '\n'); j >= 0 {
				i += j + 1
				continue
			}
			break
		}
		if quote == 0 && strings.HasPrefix(sql[i:], "/*") {
			if j := strings.Index(sql[i+2:], "*/"); j >= 0 {
				i += j + 4
				continue
			}
			break
		}
		c := sql[i]
		if quote != 0 {
			stmt.WriteByte(c)
			if c == quote {
				if i+1 < len(sql) && sql[i+1] == quote {
					stmt.WriteByte(sql[i+1])
					i += 2
					continue
				}
				quote = 0
			}
			if c == '\\' && i+1 < len(sql) {
				stmt.WriteByte(sql[i+1])
				i += 2
				continue
			}
			i++
			continue
		}
		if c == '\'' || c == '"' || c == '`' {
			quote = c
			stmt.WriteByte(c)
			i++
			continue
		}
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(stmt.String())), "CREATE ") && !routine {
			u := strings.ToUpper(strings.TrimSpace(stmt.String()))
			routine = strings.HasPrefix(u, "CREATE PROCEDURE") || strings.HasPrefix(u, "CREATE FUNCTION") || strings.HasPrefix(u, "CREATE TRIGGER") || strings.HasPrefix(u, "CREATE EVENT")
		}
		if routine && (c == 'B' || c == 'b') && strings.HasPrefix(strings.ToUpper(sql[i:]), "BEGIN") {
			bodyDepth++
			stmt.WriteString(sql[i : i+5])
			i += 5
			continue
		}
		if routine && (c == 'E' || c == 'e') && strings.HasPrefix(strings.ToUpper(sql[i:]), "END") {
			bodyDepth--
			stmt.WriteString(sql[i : i+3])
			i += 3
			continue
		}
		if strings.HasPrefix(sql[i:], delimiter) {
			if !routine || bodyDepth <= 0 {
				if !routine {
					out = append(out, stmt.String())
				}
				stmt.Reset()
				routine = false
				bodyDepth = 0
			}
			i += len(delimiter)
			continue
		}
		stmt.WriteByte(c)
		i++
	}
	return out
}

func restoreSchemaTables(ctx context.Context, runner exec.Runner, schema string) ([]string, error) {
	if (&validate.V{}).DBName(schema) != nil {
		return nil, fmt.Errorf("invalid restore schema")
	}
	out, err := runSQL(ctx, runner, fmt.Sprintf("SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA='%s' AND TABLE_TYPE='BASE TABLE' ORDER BY TABLE_NAME;", schema))
	if err != nil {
		return nil, err
	}
	if out == "" {
		return []string{}, nil
	}
	return strings.Split(out, "\n"), nil
}

// ValidateRestoreScratch confirms the imported scratch schema contains exactly
// the table set declared by the dump before maintenance or live mutation.
func ValidateRestoreScratch(ctx context.Context, runner exec.Runner, scratch string, expected []string) error {
	if len(expected) == 0 {
		return fmt.Errorf("restore dump contains no tables")
	}
	got, err := restoreSchemaTables(ctx, runner, scratch)
	if err != nil {
		return err
	}
	want := append([]string(nil), expected...)
	sort.Strings(want)
	sort.Strings(got)
	if len(got) != len(want) {
		return fmt.Errorf("restore scratch table set mismatch")
	}
	for i := range got {
		if !validRestoreTable.MatchString(got[i]) || got[i] != want[i] {
			return fmt.Errorf("restore scratch table set mismatch")
		}
	}
	return nil
}

// SwapRestoreTables moves old tables to a provenance-owned holding schema and
// swaps validated scratch tables into the live schema one atomic RENAME each.
// A failed swap intentionally leaves both schemas and their markers for an
// operator; it never attempts a reverse swap or automatic replay.
func SwapRestoreTables(ctx context.Context, runner exec.Runner, live, scratch, old, owner string, expected []string) error {
	for _, n := range []string{live, scratch, old} {
		if (&validate.V{}).DBName(n) != nil {
			return fmt.Errorf("invalid restore schema")
		}
	}
	if err := ValidateRestoreScratch(ctx, runner, scratch, expected); err != nil {
		return err
	}
	restoredObjects, err := RestoreObjects(ctx, runner, scratch)
	if err != nil {
		return err
	}
	liveObjects, err := RestoreObjects(ctx, runner, live)
	if err != nil {
		return err
	}
	want := append([]string(nil), expected...)
	sort.Strings(want)
	if err := ManagedCreateRestoreSchemaFresh(ctx, runner, old, owner); err != nil {
		return err
	}
	// Triggers must be removed from both schemas before moving tables across
	// databases. Other live objects are removed so the restored set is exact.
	if err = dropRestoreObjects(ctx, runner, live, liveObjects); err != nil {
		return err
	}
	if err = dropRestoreObjects(ctx, runner, scratch, restoredObjects); err != nil {
		return err
	}
	liveTables, err := restoreSchemaTables(ctx, runner, live)
	if err != nil {
		return err
	}
	liveSet := map[string]bool{}
	for _, n := range liveTables {
		if !validRestoreTable.MatchString(n) {
			return fmt.Errorf("unsafe live table name")
		}
		liveSet[n] = true
	}
	for _, n := range want {
		var stmt string
		if liveSet[n] {
			stmt = fmt.Sprintf("RENAME TABLE `%s`.`%s` TO `%s`.`%s`, `%s`.`%s` TO `%s`.`%s`", live, n, old, n, scratch, n, live, n)
		} else {
			stmt = fmt.Sprintf("RENAME TABLE `%s`.`%s` TO `%s`.`%s`", scratch, n, live, n)
		}
		if _, err = runSQL(ctx, runner, stmt+";"); err != nil {
			return err
		}
	}
	for _, n := range liveTables {
		found := false
		for _, w := range want {
			if n == w {
				found = true
				break
			}
		}
		if !found {
			if _, err = runSQL(ctx, runner, fmt.Sprintf("RENAME TABLE `%s`.`%s` TO `%s`.`%s`;", live, n, old, n)); err != nil {
				return err
			}
		}
	}
	if err = createRestoreObjects(ctx, runner, live, restoredObjects); err != nil {
		return err
	}
	if err = ManagedDropRestoreSchema(ctx, runner, old, owner); err != nil {
		return err
	}
	return ManagedDropRestoreSchema(ctx, runner, scratch, owner)
}
