package database

import (
	"context"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"novapanel/internal/exec"
	"novapanel/internal/id"
	"novapanel/internal/validate"
)

type RestoreObject struct {
	Kind, Name, Table, Body                                                      string
	Timing, Event, Security                                                      string
	Parameters                                                                   []RestoreParameter
	ReturnType, DataAccess, Deterministic                                        string
	EventType, ExecuteAt, Every, IntervalField, Starts, Ends, Completion, Status string
}
type RestoreParameter struct{ Mode, Name, Type string }

var restoreTypePattern = regexp.MustCompile(`^[A-Za-z0-9_ (),.'+-]{1,256}$`)
var restoreDatePattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9:. -]{8,20}$`)

func decodeRestoreHex(v string) (string, error) {
	b, err := hex.DecodeString(v)
	if err != nil || strings.ContainsRune(string(b), '\x00') {
		return "", fmt.Errorf("invalid stored DDL")
	}
	return string(b), nil
}
func objectRows(ctx context.Context, runner exec.Runner, q string) ([][]string, error) {
	out, err := runSQL(ctx, runner, q)
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	lines := strings.Split(out, "\n")
	rows := make([][]string, 0, len(lines))
	for _, line := range lines {
		rows = append(rows, strings.Split(line, "\t"))
	}
	return rows, nil
}

// RestoreObjects reads only MariaDB's parsed scratch objects; names and bodies
// are validated before they are used to construct statements for the live DB.
func RestoreObjects(ctx context.Context, runner exec.Runner, schema string) ([]RestoreObject, error) {
	if (&validate.V{}).DBName(schema) != nil {
		return nil, fmt.Errorf("invalid restore schema")
	}
	objects := []RestoreObject{}
	rows, err := objectRows(ctx, runner, fmt.Sprintf("SELECT TABLE_NAME,HEX(VIEW_DEFINITION),SECURITY_TYPE FROM information_schema.VIEWS WHERE TABLE_SCHEMA='%s' ORDER BY TABLE_NAME;", schema))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if len(r) != 3 {
			return nil, fmt.Errorf("invalid view metadata")
		}
		body, e := decodeRestoreHex(r[1])
		if e != nil {
			return nil, e
		}
		objects = append(objects, RestoreObject{Kind: "view", Name: r[0], Body: body, Security: r[2]})
	}
	rows, err = objectRows(ctx, runner, fmt.Sprintf("SELECT ROUTINE_NAME,ROUTINE_TYPE,HEX(ROUTINE_DEFINITION),SQL_DATA_ACCESS,IS_DETERMINISTIC FROM information_schema.ROUTINES WHERE ROUTINE_SCHEMA='%s' ORDER BY ROUTINE_NAME;", schema))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if len(r) != 5 {
			return nil, fmt.Errorf("invalid routine metadata")
		}
		body, e := decodeRestoreHex(r[2])
		if e != nil {
			return nil, e
		}
		obj := RestoreObject{Kind: strings.ToLower(r[1]), Name: r[0], Body: body, DataAccess: r[3], Deterministic: r[4]}
		if !validRestoreTable.MatchString(obj.Name) {
			return nil, fmt.Errorf("unsafe routine name")
		}
		pr, pe := objectRows(ctx, runner, fmt.Sprintf("SELECT COALESCE(PARAMETER_MODE,''),COALESCE(PARAMETER_NAME,''),COALESCE(HEX(DTD_IDENTIFIER),'') FROM information_schema.PARAMETERS WHERE SPECIFIC_SCHEMA='%s' AND SPECIFIC_NAME='%s' ORDER BY ORDINAL_POSITION;", schema, obj.Name))
		if pe != nil {
			return nil, pe
		}
		for _, p := range pr {
			if len(p) != 3 {
				return nil, fmt.Errorf("invalid routine parameter")
			}
			typ, e := decodeRestoreHex(p[2])
			if e != nil {
				return nil, e
			}
			if p[0] == "" {
				obj.ReturnType = typ
				continue
			}
			obj.Parameters = append(obj.Parameters, RestoreParameter{Mode: p[0], Name: p[1], Type: typ})
		}
		objects = append(objects, obj)
	}
	rows, err = objectRows(ctx, runner, fmt.Sprintf("SELECT EVENT_NAME,EVENT_TYPE,COALESCE(DATE_FORMAT(EXECUTE_AT,'%%Y-%%m-%%d %%H:%%i:%%s'),''),COALESCE(INTERVAL_VALUE,''),COALESCE(INTERVAL_FIELD,''),COALESCE(DATE_FORMAT(STARTS,'%%Y-%%m-%%d %%H:%%i:%%s'),''),COALESCE(DATE_FORMAT(ENDS,'%%Y-%%m-%%d %%H:%%i:%%s'),''),ON_COMPLETION,STATUS,HEX(EVENT_DEFINITION) FROM information_schema.EVENTS WHERE EVENT_SCHEMA='%s' ORDER BY EVENT_NAME;", schema))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if len(r) != 10 {
			return nil, fmt.Errorf("invalid event metadata")
		}
		body, e := decodeRestoreHex(r[9])
		if e != nil {
			return nil, e
		}
		objects = append(objects, RestoreObject{Kind: "event", Name: r[0], EventType: r[1], ExecuteAt: r[2], Every: r[3], IntervalField: r[4], Starts: r[5], Ends: r[6], Completion: r[7], Status: r[8], Body: body})
	}
	rows, err = objectRows(ctx, runner, fmt.Sprintf("SELECT TRIGGER_NAME,EVENT_OBJECT_TABLE,ACTION_TIMING,EVENT_MANIPULATION,HEX(ACTION_STATEMENT) FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA='%s' ORDER BY TRIGGER_NAME;", schema))
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if len(r) != 5 {
			return nil, fmt.Errorf("invalid trigger metadata")
		}
		body, e := decodeRestoreHex(r[4])
		if e != nil {
			return nil, e
		}
		objects = append(objects, RestoreObject{Kind: "trigger", Name: r[0], Table: r[1], Timing: r[2], Event: r[3], Body: body})
	}
	sort.Slice(objects, func(i, j int) bool {
		if objects[i].Kind != objects[j].Kind {
			return objects[i].Kind < objects[j].Kind
		}
		return objects[i].Name < objects[j].Name
	})
	for _, o := range objects {
		if !validRestoreTable.MatchString(o.Name) || o.Body == "" {
			return nil, fmt.Errorf("unsafe or empty restore object")
		}
		if _, err := restoreObjectCreateSQL(schema, o); err != nil {
			return nil, err
		}
	}
	return objects, nil
}

func restoreObjectCreateSQL(schema string, o RestoreObject) (string, error) {
	if (&validate.V{}).DBName(schema) != nil || !validRestoreTable.MatchString(o.Name) || o.Body == "" {
		return "", fmt.Errorf("invalid restore object")
	}
	qualified := fmt.Sprintf("`%s`.`%s`", schema, o.Name)
	switch o.Kind {
	case "view":
		return fmt.Sprintf("CREATE OR REPLACE SQL SECURITY INVOKER VIEW %s AS %s;", qualified, o.Body), nil
	case "procedure", "function":
		params := make([]string, 0, len(o.Parameters))
		for _, p := range o.Parameters {
			if !validRestoreTable.MatchString(p.Name) || (p.Mode != "IN" && p.Mode != "OUT" && p.Mode != "INOUT") || !restoreTypePattern.MatchString(p.Type) {
				return "", fmt.Errorf("invalid routine parameter")
			}
			params = append(params, p.Mode+" `"+p.Name+"` "+p.Type)
		}
		access := map[string]bool{"CONTAINS SQL": true, "NO SQL": true, "READS SQL DATA": true, "MODIFIES SQL DATA": true}
		if !access[o.DataAccess] {
			return "", fmt.Errorf("invalid routine access mode")
		}
		head := "CREATE " + strings.ToUpper(o.Kind) + " " + qualified + " (" + strings.Join(params, ",") + ")"
		if o.Kind == "function" {
			if !restoreTypePattern.MatchString(o.ReturnType) {
				return "", fmt.Errorf("invalid function return type")
			}
			head += " RETURNS " + o.ReturnType
			if o.Deterministic == "YES" {
				head += " DETERMINISTIC"
			} else if o.Deterministic != "NO" {
				return "", fmt.Errorf("invalid function determinism")
			}
		}
		head += " " + o.DataAccess + " SQL SECURITY INVOKER "
		return restoreDelimited(head + o.Body), nil
	case "event":
		schedule := ""
		if o.EventType == "ONE TIME" && restoreDatePattern.MatchString(o.ExecuteAt) {
			schedule = "AT '" + o.ExecuteAt + "'"
		} else if o.EventType == "RECURRING" && validInterval(o.Every, o.IntervalField) {
			schedule = "EVERY " + o.Every + " " + o.IntervalField
			if o.Starts != "" {
				if !restoreDatePattern.MatchString(o.Starts) {
					return "", fmt.Errorf("invalid event start")
				}
				schedule += " STARTS '" + o.Starts + "'"
			}
			if o.Ends != "" {
				if !restoreDatePattern.MatchString(o.Ends) {
					return "", fmt.Errorf("invalid event end")
				}
				schedule += " ENDS '" + o.Ends + "'"
			}
		} else {
			return "", fmt.Errorf("invalid event schedule")
		}
		completion := "NOT PRESERVE"
		if o.Completion == "PRESERVE" {
			completion = "PRESERVE"
		} else if o.Completion != "NOT PRESERVE" {
			return "", fmt.Errorf("invalid event completion")
		}
		state := "DISABLE"
		if o.Status == "ENABLED" {
			state = "ENABLE"
		} else if o.Status != "DISABLED" && o.Status != "SLAVESIDE_DISABLED" {
			return "", fmt.Errorf("invalid event state")
		}
		return restoreDelimited(fmt.Sprintf("CREATE EVENT %s ON SCHEDULE %s ON COMPLETION %s %s DO %s", qualified, schedule, completion, state, o.Body)), nil
	case "trigger":
		if !validRestoreTable.MatchString(o.Table) || (o.Timing != "BEFORE" && o.Timing != "AFTER") || (o.Event != "INSERT" && o.Event != "UPDATE" && o.Event != "DELETE") {
			return "", fmt.Errorf("invalid trigger metadata")
		}
		return restoreDelimited(fmt.Sprintf("CREATE TRIGGER %s %s %s ON `%s`.`%s` FOR EACH ROW %s", qualified, o.Timing, o.Event, schema, o.Table, o.Body)), nil
	default:
		return "", fmt.Errorf("unsupported restore object")
	}
}

func restoreDelimited(sql string) string {
	d := "__NOVAPANEL_RESTORE_"
	if strings.Contains(sql, d) {
		return ""
	}
	if token, err := id.New(); err == nil {
		d += token + "__"
	} else {
		d += "END_6F3A__"
	}
	return "DELIMITER " + d + "\n" + sql + d + "\nDELIMITER ;"
}
func validInterval(value, field string) bool {
	if !regexp.MustCompile(`^[0-9]{1,9}$`).MatchString(value) {
		return false
	}
	switch field {
	case "YEAR", "QUARTER", "MONTH", "WEEK", "DAY", "HOUR", "MINUTE", "SECOND", "YEAR_MONTH", "DAY_HOUR", "DAY_MINUTE", "DAY_SECOND", "HOUR_MINUTE", "HOUR_SECOND", "MINUTE_SECOND":
		return true
	}
	return false
}

func dropRestoreObjects(ctx context.Context, runner exec.Runner, schema string, objects []RestoreObject) error {
	for _, o := range orderRestoreObjects(objects, false) {
		var stmt string
		name := fmt.Sprintf("`%s`.`%s`", schema, o.Name)
		switch o.Kind {
		case "trigger":
			stmt = "DROP TRIGGER IF EXISTS " + name
		case "view":
			stmt = "DROP VIEW IF EXISTS " + name
		case "procedure", "function":
			stmt = "DROP " + strings.ToUpper(o.Kind) + " IF EXISTS " + name
		case "event":
			stmt = "DROP EVENT IF EXISTS " + name
		default:
			return fmt.Errorf("unsupported restore object")
		}
		if _, err := runSQL(ctx, runner, stmt+";"); err != nil {
			return err
		}
	}
	return nil
}

func createRestoreObjects(ctx context.Context, runner exec.Runner, schema string, objects []RestoreObject) error {
	for _, o := range orderRestoreObjects(objects, true) {
		stmt, err := restoreObjectCreateSQL(schema, o)
		if err != nil {
			return err
		}
		if stmt == "" {
			return fmt.Errorf("unsafe restore DDL delimiter")
		}
		if _, err = runSQL(ctx, runner, stmt); err != nil {
			return err
		}
	}
	return nil
}

func orderRestoreObjects(objects []RestoreObject, create bool) []RestoreObject {
	out := append([]RestoreObject(nil), objects...)
	rank := func(k string) int {
		if create {
			switch k {
			case "function", "procedure":
				return 0
			case "view":
				return 1
			case "trigger":
				return 2
			case "event":
				return 3
			}
		} else {
			switch k {
			case "trigger":
				return 0
			case "view":
				return 1
			case "function", "procedure":
				return 2
			case "event":
				return 3
			}
		}
		return 4
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := rank(out[i].Kind), rank(out[j].Kind)
		if ri != rj {
			return ri < rj
		}
		return false
	})
	if create {
		var views []RestoreObject
		for _, o := range out {
			if o.Kind == "view" {
				views = append(views, o)
			}
		}
		ordered := make([]RestoreObject, 0, len(views))
		state := map[string]uint8{}
		var visit func(RestoreObject)
		visit = func(o RestoreObject) {
			if state[o.Name] != 0 {
				return
			}
			state[o.Name] = 1
			for _, dep := range views {
				if dep.Name != o.Name && state[dep.Name] == 0 && regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(dep.Name)+`\b`).MatchString(o.Body) {
					visit(dep)
				}
			}
			state[o.Name] = 2
			ordered = append(ordered, o)
		}
		for _, o := range views {
			visit(o)
		}
		index := 0
		for i := range out {
			if out[i].Kind == "view" {
				out[i] = ordered[index]
				index++
			}
		}
	}
	return out
}
