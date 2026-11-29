package database

import (
	"context"
	"errors"
	"io"
	"novapanel/internal/exec"
	"reflect"
	"strings"
	"testing"
)

func TestExpectedRestoreTables(t *testing.T) {
	dump := []byte("CREATE TABLE `wp_options` (id int);\nCREATE TABLE IF NOT EXISTS `wp_posts` (id int);\n")
	got, err := ExpectedRestoreTables(dump)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"wp_options", "wp_posts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tables=%v want=%v", got, want)
	}
}

type restoreSQLRunner struct {
	statements []string
	markers    map[string]string
	schemas    map[string]bool
	failRename bool
}

func (r *restoreSQLRunner) Run(_ context.Context, _ string, args []string, opts exec.RunOpts) ([]byte, []byte, int, error) {
	stmtBytes, _ := io.ReadAll(opts.Stdin)
	stmt := strings.TrimSpace(string(stmtBytes))
	r.statements = append(r.statements, stmt)
	switch {
	case strings.Contains(stmt, "information_schema.SCHEMATA WHERE SCHEMA_NAME='novapanel'"):
		return []byte("1"), nil, 0, nil
	case strings.Contains(stmt, "SELECT CONCAT("):
		return []byte("1:5:5:2:2:0:0:0"), nil, 0, nil
	case strings.Contains(stmt, "USER_PRIVILEGES"):
		return []byte("0"), nil, 0, nil
	case strings.Contains(stmt, "information_schema.TABLES"):
		if strings.Contains(stmt, "TABLE_SCHEMA='scratch'") {
			return []byte("t1\nt2"), nil, 0, nil
		}
		if strings.Contains(stmt, "TABLE_SCHEMA='live'") {
			return []byte("t1\nextra"), nil, 0, nil
		}
		return nil, nil, 0, nil
	case strings.Contains(stmt, "COALESCE((SELECT phase FROM novapanel.managed_objects") && strings.Contains(stmt, "information_schema.SCHEMATA"):
		name := ""
		if strings.Contains(stmt, "name='old'") {
			name = "old"
		}
		if strings.Contains(stmt, "name='scratch'") {
			name = "scratch"
		}
		phase := r.markers[name]
		if phase == "" {
			phase = "none"
		}
		present := "0"
		if r.schemas[name] {
			present = "1"
		}
		owner := ""
		if phase != "none" {
			owner = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
		}
		return []byte(phase + "\t" + present + "\t" + owner), nil, 0, nil
	case strings.Contains(stmt, "SELECT COALESCE((SELECT phase FROM novapanel.managed_objects"):
		if strings.Contains(stmt, "name='old'") {
			if r.markers["old"] == "" {
				return []byte("none"), nil, 0, nil
			}
			return []byte(r.markers["old"]), nil, 0, nil
		}
		if r.markers["scratch"] == "" {
			return []byte("none"), nil, 0, nil
		}
		return []byte(r.markers["scratch"]), nil, 0, nil
	case strings.Contains(stmt, "SELECT COALESCE((SELECT obj_id FROM novapanel.managed_objects"):
		return []byte("none"), nil, 0, nil
	case strings.HasPrefix(stmt, "INSERT INTO novapanel.managed_objects"):
		name := "scratch"
		if strings.Contains(stmt, "'old'") {
			name = "old"
		}
		r.markers[name] = "reserved"
		return nil, nil, 0, nil
	case strings.HasPrefix(stmt, "CREATE DATABASE"):
		name := "scratch"
		if strings.Contains(stmt, "`old`") {
			name = "old"
		}
		r.schemas[name] = true
		return nil, nil, 0, nil
	case strings.HasPrefix(stmt, "UPDATE novapanel.managed_objects SET phase='created'"):
		name := "scratch"
		if strings.Contains(stmt, "name='old'") {
			name = "old"
		}
		r.markers[name] = "created"
		return nil, nil, 0, nil
	case strings.HasPrefix(stmt, "UPDATE novapanel.managed_objects SET phase='deleting'"):
		name := "scratch"
		if strings.Contains(stmt, "name='old'") {
			name = "old"
		}
		r.markers[name] = "deleting"
		return nil, nil, 0, nil
	case strings.HasPrefix(stmt, "DELETE FROM novapanel.managed_objects"):
		name := "scratch"
		if strings.Contains(stmt, "name='old'") {
			name = "old"
		}
		delete(r.markers, name)
		return nil, nil, 0, nil
	case strings.HasPrefix(stmt, "DROP DATABASE"):
		name := "scratch"
		if strings.Contains(stmt, "`old`") {
			name = "old"
		}
		delete(r.schemas, name)
		return nil, nil, 0, nil
	case strings.HasPrefix(stmt, "RENAME TABLE"):
		if r.failRename {
			return nil, nil, 1, errors.New("interrupted")
		}
		return nil, nil, 0, nil
	}
	_ = args
	return nil, nil, 0, nil
}

func TestSwapRestoreTablesIsAtomicAndCleansSidecars(t *testing.T) {
	r := &restoreSQLRunner{markers: map[string]string{"scratch": "created"}, schemas: map[string]bool{"scratch": true}}
	if err := SwapRestoreTables(context.Background(), r, "live", "scratch", "old", "01ARZ3NDEKTSV4RRFFQ69G5FAV", []string{"t1", "t2"}); err != nil {
		t.Fatalf("%v; statements=%v", err, r.statements)
	}
	var swaps []string
	for _, s := range r.statements {
		if strings.HasPrefix(s, "RENAME TABLE") {
			swaps = append(swaps, s)
		}
	}
	if len(swaps) != 3 {
		t.Fatalf("swap statements=%v", swaps)
	}
	if !strings.Contains(swaps[0], "TO `old`.`t1`, `scratch`.`t1` TO `live`.`t1`") {
		t.Fatalf("not paired atomic rename: %s", swaps[0])
	}
	if !strings.Contains(swaps[2], "`live`.`extra` TO `old`.`extra`") {
		t.Fatalf("absent table not retired: %s", swaps[2])
	}
	if r.schemas["old"] || r.schemas["scratch"] || len(r.markers) != 0 {
		t.Fatalf("sidecars remain: schemas=%v markers=%v", r.schemas, r.markers)
	}
}

func TestValidateRestoreScratchRejectsMismatchBeforeRename(t *testing.T) {
	r := &restoreSQLRunner{markers: map[string]string{}, schemas: map[string]bool{"scratch": true}}
	if err := ValidateRestoreScratch(context.Background(), r, "scratch", []string{"missing"}); err == nil {
		t.Fatal("accepted mismatched scratch table set")
	}
	for _, stmt := range r.statements {
		if strings.HasPrefix(stmt, "RENAME TABLE") {
			t.Fatal("scratch validation attempted a live rename")
		}
	}
}

func TestSwapRestoreInterruptedDoesNotRepeat(t *testing.T) {
	r := &restoreSQLRunner{markers: map[string]string{"scratch": "created"}, schemas: map[string]bool{"scratch": true}, failRename: true}
	id := "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	if err := SwapRestoreTables(context.Background(), r, "live", "scratch", "old", id, []string{"t1", "t2"}); err == nil {
		t.Fatal("expected injected interruption")
	}
	n := 0
	for _, s := range r.statements {
		if strings.HasPrefix(s, "RENAME TABLE") {
			n++
		}
	}
	r.failRename = false
	if err := SwapRestoreTables(context.Background(), r, "live", "scratch", "old", id, []string{"t1", "t2"}); err == nil {
		t.Fatal("interrupted old schema must block an automatic reswap")
	}
	n2 := 0
	for _, s := range r.statements {
		if strings.HasPrefix(s, "RENAME TABLE") {
			n2++
		}
	}
	if n2 != n {
		t.Fatalf("replay attempted extra swaps: %d -> %d", n, n2)
	}
}

func TestExpectedRestoreTablesRejectsEmptyOrUnsafe(t *testing.T) {
	for _, dump := range [][]byte{nil, []byte("CREATE TABLE `x;DROP DATABASE d` (id int);")} {
		if _, err := ExpectedRestoreTables(dump); err == nil {
			t.Fatalf("accepted unsafe dump %q", dump)
		}
	}
}
