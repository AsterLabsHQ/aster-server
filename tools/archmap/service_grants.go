package archmap

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const (
	ServiceGrantsFile     = ActiveSchemaPath + "/service_grants.sql"
	ServiceExceptionsFile = "service-db-exceptions.md"
)

// GrantReports keeps the deployable manifest and its review table together.
type GrantReports struct {
	SQL        bytes.Buffer
	Exceptions bytes.Buffer
}

// ExceptionTasks annotates existing SQL effects. A task can never add a grant.
type ExceptionTasks struct {
	Writes      map[string]string `yaml:"writes"`
	Locks       map[string]string `yaml:"locks"`
	WriteTables map[string]string `yaml:"write_tables"`
	LockTables  map[string]string `yaml:"lock_tables"`
}

// The checked-in inventory is also the SQL installed by migrate. Provisioning
// and readiness therefore consume the same rows, including function overloads.
func WriteServiceGrants(output *GrantReports, inventory SQLInventory, owners map[string]string, direct map[string]RuntimeSQL, tasks map[string]ExceptionTasks) error {
	var rows, missing []string
	checksums := make(map[string]string)
	usedLocks := make(map[string]bool)
	type edge struct{ source, kind, owner string }
	unused := make(map[edge]bool)
	for source, t := range tasks {
		for target := range t.Writes {
			unused[edge{source, "write", target}] = true
		}
		for table := range t.WriteTables {
			unused[edge{source, "write_table", table}] = true
		}
		for table := range t.LockTables {
			unused[edge{source, "lock_table", table}] = true
		}
		for target := range t.Locks {
			unused[edge{source, "lock", target}] = true
		}
	}
	report := &output.Exceptions
	fmt.Fprint(report, "# 服务数据库例外清单\n\n由 `cmd/archmap` 生成。按目标归属统计，每个账号每张表只计一次例外，写入与行锁可同时出现。基础设施、视图、函数另见[完整授权](../../internal/data/schema/service_grants.sql)。\n\n")
	fmt.Fprint(report, "S、I、U、D 分别表示 SELECT、INSERT、UPDATE、DELETE，L 表示锁定读取。含 L 且不含 U 时，UPDATE 仅限只能为 NULL 的 `runtime_lock` 列。任务编号见[架构门禁](architecture-guard.md#服务数据库授权)。\n")
	fmt.Fprint(report, "\n来源按 `internal/` 下的包、接收者和函数名列出，匿名函数归入外层函数。`SQL` 表示数据库函数，`VIEW` 表示传递行锁的视图。扫描从各节的 `cmd/<服务名>` 入口展开，也计入自有表允许操作触发的函数。已绑定但未调用的回调、同名同签名接口的其他实现、可达函数内不可达的闭包均可能多计。\n")
	for _, service := range sortedSQLNames(direct) {
		grants, sources, err := serviceGrants(inventory, owners, service, direct[service])
		if err != nil {
			return fmt.Errorf("%s: %w", service, err)
		}
		var own, read, exceptions, writes, locks int
		var detail strings.Builder
		role := "aster_" + service + "_runtime"
		digest := sha256.New()
		taskFor := func(kind, owner, table string, defaults, overrides map[string]string) string {
			if task, ok := overrides[table]; ok {
				delete(unused, edge{service, kind + "_table", table})
				return strings.TrimSpace(task)
			}
			delete(unused, edge{service, kind, owner})
			return strings.TrimSpace(defaults[owner])
		}
		t := tasks[service]
		for _, name := range sortedSQLNames(grants) {
			modes := grants[name]
			column := ""
			if strings.Contains(modes, "l") && !strings.Contains(modes, "u") {
				column = inventory.LockColumns[name]
				if !usedLocks[name] {
					if err := inventory.validateLockColumn(name, column); err != nil {
						return err
					}
					usedLocks[name] = true
				}
			}
			owner := owners[name]
			task := ""
			switch {
			case owner == "" || owner == PerServiceInfra:
			case owner == service:
				own++
			case modes == "s":
				read++
			default:
				exceptions++
				if strings.ContainsAny(modes, "iud") {
					writes++
					task = taskFor("write", owner, name, t.Writes, t.WriteTables)
					if task == "" {
						missing = append(missing, fmt.Sprintf("%s -> %s.%s write (%s)", service, owner, name, modes))
					}
				}
				if strings.Contains(modes, "l") {
					locks++
					lock := taskFor("lock", owner, name, t.Locks, t.LockTables)
					if lock == "" {
						missing = append(missing, fmt.Sprintf("%s -> %s.%s row lock", service, owner, name))
					}
					task = strings.TrimSpace(task + " " + lock)
				}
				fmt.Fprintf(&detail, "| `%s` | %s | %s | %s | `%s` |\n", name, owner, strings.ToUpper(modes), task, strings.Join(sortedUnique(sources[name]), "`、`"))
			}
			// A different lock column changes the effective UPDATE grant.
			fmt.Fprintf(digest, "%s\x00%s\x00", name, modes)
			if column != "" {
				fmt.Fprintf(digest, "%s\x00", column)
			}
			fields := []string{role, name, owner, modes, task}
			for i, v := range fields {
				fields[i] = "'" + strings.ReplaceAll(v, "'", "''") + "'"
			}
			lock := "NULL"
			if column != "" {
				lock = "'" + column + "'"
			}
			rows = append(rows, "    ("+strings.Join(fields, ", ")+", "+lock+")")
		}
		checksums[role] = fmt.Sprintf("%x", digest.Sum(nil))
		fmt.Fprintf(report, "\n## %s\n\n本服务 %d 张，跨服务只读 %d 张，例外 %d 张（写入 %d 张，锁定读取 %d 张）。\n\n", service, own, read, exceptions, writes, locks)
		if exceptions > 0 {
			fmt.Fprint(report, "| 表 | 归属 | 操作 | 任务 | 写入或锁定来源 |\n| --- | --- | --- | --- | --- |\n", detail.String())
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("register db_exception_tasks in service-boundaries.yaml for:\n- %s", strings.Join(missing, "\n- "))
	}
	if len(unused) > 0 {
		var stale []string
		for item := range unused {
			stale = append(stale, item.source+" "+item.kind+" -> "+item.owner)
		}
		slices.Sort(stale)
		return fmt.Errorf("remove unused db_exception_tasks from service-boundaries.yaml and regenerate grants: %s", strings.Join(stale, ", "))
	}
	for _, table := range sortedSQLNames(inventory.LockColumns) {
		if !usedLocks[table] {
			return fmt.Errorf("unused db_lock_columns entry for %s", table)
		}
	}
	body := strings.Join(rows, ",\n") + "\n) AS grants(role_name, object_name, owner_service, permissions, task, lock_column);\n"
	header, err := json.Marshal(checksums)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(&output.SQL, `-- Generated by cmd/archmap. See docs/arch/architecture-guard.md.
-- s SELECT, i INSERT, u UPDATE, d DELETE, l row lock, x EXECUTE.
CREATE OR REPLACE VIEW runtime_service_grants AS
SELECT role_name, object_name, owner_service, permissions, task,
       $checksums$%s$checksums$::jsonb ->> grants.role_name AS grants_checksum, lock_column
FROM (VALUES
%s`, header, body)
	if err != nil {
		return err
	}
	return validateServiceGrantsSQL(output.SQL.Bytes())
}

func serviceGrants(inventory SQLInventory, owners map[string]string, service string, direct RuntimeSQL) (map[string]string, map[string][]string, error) {
	// Expand all legitimate owner mutations, even when no current handler
	// performs them. The database may run a trigger on each of these paths.
	for table, owner := range owners {
		if owner != service {
			continue
		}
		direct.Reads = append(direct.Reads, table)
		for _, op := range []string{"insert", "update", "delete"} {
			if column, protected := inventory.writePolicy[table]; protected && (op == "delete" || op == "update" && column == "") {
				continue
			}
			direct.Writes = append(direct.Writes, SQLWrite{Operation: op, Table: table})
		}
	}
	effects, err := ExpandRuntimeSQL(inventory, direct)
	if err != nil {
		return nil, nil, err
	}
	views := indexSQLDependencies(inventory).views
	grants := map[string]string{"runtime_schema_status": "s"}
	for _, table := range effects.Reads {
		if _, view := views[table]; view || owners[table] != "" {
			grants[table] = "s"
		} else if table != "runtime_schema_status" {
			// FROM can name a sequence regardless of its spelling. A read
			// outside the registered tables and views must not disappear.
			return nil, nil, fmt.Errorf("unregistered runtime read %s; sequence privileges require manual registration", table)
		}
	}
	for _, write := range effects.Writes {
		table := write.Table
		if owners[table] == "" {
			return nil, nil, fmt.Errorf("unregistered runtime write %s", table)
		}
		if write.Operation == "lock" {
			return nil, nil, fmt.Errorf("LOCK TABLE %s requires explicit review", table)
		}
		if write.Operation != "insert" {
			grants[table] += "s"
		}
		grants[table] += write.Operation[:1]
	}
	for _, table := range effects.Locks {
		if owners[table] == "" {
			return nil, nil, fmt.Errorf("unregistered row lock %s", table)
		}
		grants[table] += "sl"
		// Each service gets its own copy of these tables, so that a row lock can
		// use the UPDATE privilege of an owner and needs no lock column.
		if owners[table] == PerServiceInfra {
			grants[table] += "u"
		}
	}
	for table, modes := range grants {
		if column, protected := inventory.writePolicy[table]; protected && (strings.Contains(modes, "d") || column == "" && strings.ContainsAny(modes, "ul")) {
			return nil, nil, fmt.Errorf("runtime_table_write_policy forbids requested privileges on %s", table)
		}
		grants[table] = ""
		for _, mode := range "siudl" {
			if strings.ContainsRune(modes, mode) {
				grants[table] += string(mode)
			}
		}
	}
	for _, fn := range inventory.Functions {
		if slices.Contains(effects.Routines, fn.Name) {
			// The inventory preserves parameter names. PostgreSQL oidvectortypes
			// identifies overloads by their argument types alone.
			args := strings.TrimSuffix(strings.TrimPrefix(fn.Signature, fn.Name+"("), ")")
			var types []string
			if args != "" {
				for _, arg := range strings.Split(args, ",") {
					_, typ, ok := strings.Cut(strings.TrimSpace(arg), " ")
					if !ok {
						return nil, nil, fmt.Errorf("expected named argument in %s", fn.Signature)
					}
					types = append(types, strings.ReplaceAll(typ, " [ ]", "[]"))
				}
			}
			grants[fn.Name+"("+strings.Join(types, ", ")+")"] = "x"
		}
	}
	return grants, effects.sources, nil
}

// Keep repeatable grants separate from the single baseline. A statement
// allowlist also excludes procedural blocks containing dynamic DDL.
func validateServiceGrantsSQL(source []byte) error {
	tokens, err := tokenizeSQL(string(source), 1)
	if err != nil {
		return fmt.Errorf("%s: %w", ServiceGrantsFile, err)
	}
	for start := 0; start < len(tokens); {
		end := sqlStatementEnd(tokens, start)
		stmt := tokens[start:end]
		start = end + 1
		switch {
		case len(stmt) == 0, sqlIs(stmt, 0, "grant"), sqlIs(stmt, 0, "revoke"),
			sqlIs(stmt, 0, "create", "view"), sqlIs(stmt, 0, "create", "or", "replace", "view"),
			sqlIs(stmt, 0, "insert"), sqlIs(stmt, 0, "update"), sqlIs(stmt, 0, "delete"), sqlIs(stmt, 0, "values"):
			continue
		default:
			return fmt.Errorf("%s:%d allows only grants, views and data. Move table DDL to %s", ServiceGrantsFile, stmt[0].line, ActiveBaselineSQL)
		}
	}
	return nil
}

// CheckServiceGrants reports each new privilege independently of withdrawals.
func CheckServiceGrants(current, generated []byte) error {
	if err := validateServiceGrantsSQL(current); err != nil {
		return err
	}
	current = bytes.ReplaceAll(current, []byte("\r\n"), []byte("\n"))
	if bytes.Equal(current, generated) {
		return nil
	}
	if err := validateServiceGrantsSQL(generated); err != nil {
		return err
	}
	edges := func(source []byte) map[string]bool {
		result := make(map[string]bool)
		for line := range strings.Lines(string(source)) {
			if !strings.HasPrefix(line, "    ('") {
				continue
			}
			fields := strings.Split(strings.TrimPrefix(line, "    ('"), "', '")
			if len(fields) < 5 {
				continue
			}
			if len(fields) == 6 {
				column, _, _ := strings.Cut(fields[5], "'")
				result[fields[0]+" UPDATE ("+column+") "+fields[1]] = true
			}
			for _, mode := range fields[3] {
				label := map[rune]string{'s': "SELECT", 'i': "INSERT", 'u': "UPDATE", 'd': "DELETE", 'l': "ROW LOCK", 'x': "EXECUTE"}[mode]
				result[fields[0]+" "+label+" "+fields[1]] = true
			}
		}
		return result
	}
	added := edges(generated)
	for key := range edges(current) {
		delete(added, key)
	}
	const refresh = "regenerate service_grants.sql with go run -mod=readonly ./cmd/archmap"
	if len(added) > 0 {
		return fmt.Errorf("new service privileges:\n- %s\n%s and explain each addition in the PR", strings.Join(sortedSQLNames(added), "\n- "), refresh)
	}
	return fmt.Errorf("service privileges reduced or inventory out of date; %s", refresh)
}
