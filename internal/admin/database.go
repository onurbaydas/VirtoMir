package admin

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Database is one of a database server's.
type Database struct {
	Name   string `json:"name"`
	Size   int64  `json:"sizeBytes"`
	Tables int    `json:"tables"`
	System bool   `json:"system,omitempty"`
}

// DBUser may sign in to a database server.
type DBUser struct {
	Name string `json:"name"`
	Host string `json:"host,omitempty"` // MySQL: from where
	// Rights in words: the databases, or superuser.
	Rights []string `json:"rights"`
	System bool     `json:"system,omitempty"`
}

// DatabaseServer is what one of them has.
type DatabaseServer struct {
	Engine    string     `json:"engine"`
	Version   string     `json:"version"`
	Databases []Database `json:"databases"`
	Users     []DBUser   `json:"users"`
	Sessions  int        `json:"sessions"`
}

// Rows answer a query.
type Rows struct {
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
	// More: only the first ones are here.
	More bool   `json:"more"`
	Text string `json:"text"`
}

var (
	dbEngines = []string{"mysql", "postgresql", "redis", "mongodb"}
	dbNameRE  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,62}$`)
	dbHostRE  = regexp.MustCompile(`^[A-Za-z0-9.:%_-]{1,60}$`)
)

// dbScript has a function per engine that runs the statements on its input as the
// administrator the system itself lets in, without a password.
const dbScript = `my() { c=$(command -v mariadb || command -v mysql) || { echo "MariaDB or MySQL is not installed on this server." >&2; exit 44; }; if [ -f /etc/mysql/debian.cnf ] && ! "$c" -e 'select 1' >/dev/null 2>&1; then "$c" --defaults-file=/etc/mysql/debian.cnf "$@"; else "$c" "$@"; fi; }
pg() { command -v psql >/dev/null || { echo "PostgreSQL is not installed on this server." >&2; exit 44; }; cd /; if command -v runuser >/dev/null; then runuser -u postgres -- psql -X -v ON_ERROR_STOP=1 "$@"; else su -s /bin/sh postgres -c 'psql -X -v ON_ERROR_STOP=1 "$@"' -- sh "$@"; fi; }
rd() { c=$(command -v redis-cli || command -v valkey-cli) || { echo "Redis is not installed on this server." >&2; exit 44; }; f=$(ls /etc/redis/redis.conf /etc/redis/default.conf /etc/valkey/valkey.conf /etc/redis.conf 2>/dev/null | head -1); p=$(sed -n 's/^requirepass *//p' "$f" 2>/dev/null | tr -d '"'); REDISCLI_AUTH=$p "$c" "$@"; }
mg() { command -v mongosh >/dev/null || { echo "MongoDB's shell (mongosh) is not installed on this server." >&2; exit 44; }; mongosh --quiet "$@"; }
# What changes something comes as a file: its passwords are not to be seen among the arguments.
mgf() { f=$(mktemp) && cat >"$f" && mv "$f" "$f.js" && mg --file "$f.js" >&2; r=$?; rm -f "$f.js"; return $r; }
aspg() { cd /; if command -v runuser >/dev/null; then runuser -u postgres -- "$@"; else su -s /bin/sh postgres -c '"$@"' -- sh "$@"; fi; }
`

func checkEngine(e string) error {
	if !slices.Contains(dbEngines, e) {
		return notFoundf("there is no database server %q", e)
	}
	return nil
}

// DatabasesOf lists what a database server has.
func DatabasesOf(ctx context.Context, h Host, engine string) (DatabaseServer, error) {
	d := DatabaseServer{Engine: engine, Databases: []Database{}, Users: []DBUser{}}
	if err := checkEngine(engine); err != nil {
		return d, err
	}
	out, err := sh(ctx, h, dbScript+map[string]string{
		"mysql": `echo @@version; my -NBe 'select version()' || exit 1; echo @@sessions; my -NBe 'select count(*) from information_schema.processlist'
echo @@db; my -NBe 'select s.schema_name, coalesce(sum(t.data_length+t.index_length),0), count(t.table_name) from information_schema.schemata s left join information_schema.tables t on t.table_schema=s.schema_name group by s.schema_name'
echo @@user; my -NBe "select user, host, super_priv from mysql.user where user<>''"; echo @@grant; my -NBe "select user, host, db from mysql.db where user<>''"`,
		"postgresql": `echo @@version; pg -Atc 'show server_version' || exit 1; echo @@sessions; pg -Atc 'select count(*) from pg_stat_activity where client_port is not null'
echo @@db; pg -AtF "$(printf '\t')" -c 'select datname, pg_database_size(datname) from pg_database where not datistemplate' | while IFS="$(printf '\t')" read -r d n; do printf '%s\t%s\t%s\n' "$d" "$n" "$(pg -d "$d" -Atc "select count(*) from pg_class c join pg_namespace n on n.oid=c.relnamespace where c.relkind in ('r','p') and n.nspname not in ('pg_catalog','information_schema') and n.nspname not like 'pg_toast%'" </dev/null 2>/dev/null)"; done
echo @@user; pg -AtF "$(printf '\t')" -c "select rolname, '', case when rolsuper then 'Y' else 'N' end from pg_roles where rolcanlogin"
echo @@grant; pg -AtF "$(printf '\t')" -c "select r.rolname, '', d.datname from pg_database d join pg_roles r on r.oid=d.datdba where not datistemplate"`,
		"redis": `echo @@version; rd info server | tr -d '\r' | sed -nE 's/^(redis|valkey)_version://p' | tail -1; echo @@sessions; rd info clients | tr -d '\r' | sed -n 's/^connected_clients://p'
m=$(rd info memory | tr -d '\r' | sed -n 's/^used_memory://p'); echo @@db; rd info keyspace | tr -d '\r' | sed -nE 's/^db([0-9]+):keys=([0-9]+),.*/\1 0 \2/p' | tr ' ' '\t'; echo @@mem; echo "$m"; echo @@acl; rd acl list 2>/dev/null; true`,
		"mongodb": `echo @@version; mg --eval 'db.version()' || exit 1; echo @@sessions; mg --eval 'db.serverStatus().connections.current'; echo @@json; mg --eval 'JSON.stringify({d:db.adminCommand({listDatabases:1}).databases.map(d=>({n:d.name,s:Number(d.sizeOnDisk)})),u:db.getSiblingDB("admin").system.users.find().toArray().map(u=>({n:u.user,r:u.roles.map(r=>r.role+"@"+r.db)}))})'`,
	}[engine])
	if err != nil {
		return d, err
	}
	s := sections(out)
	d.Version = strings.TrimSpace(s["version"])
	d.Sessions, _ = strconv.Atoi(strings.TrimSpace(s["sessions"]))
	system := map[string][]string{"mysql": {"information_schema", "performance_schema", "mysql", "sys"}, "postgresql": {"postgres"}, "mongodb": {"admin", "config", "local"}}[engine]
	for _, l := range lines(s["db"]) {
		f := append(strings.Split(l, "\t"), "", "")
		size, _ := strconv.ParseInt(f[1], 10, 64)
		n, _ := strconv.Atoi(f[2])
		d.Databases = append(d.Databases, Database{Name: f[0], Size: size, Tables: n, System: slices.Contains(system, f[0])})
	}
	for _, l := range lines(s["user"]) {
		f := append(strings.Split(l, "\t"), "", "")
		u := DBUser{Name: f[0], Host: f[1], Rights: []string{}, System: slices.Contains([]string{"root", "postgres", "mysql", "mariadb.sys", "mysql.sys", "mysql.session", "mysql.infoschema", "debian-sys-maint"}, f[0])}
		if f[2] == "Y" {
			u.Rights = append(u.Rights, "*")
		}
		for _, g := range lines(s["grant"]) {
			if p := append(strings.Split(g, "\t"), "", ""); p[0] == u.Name && p[1] == u.Host {
				u.Rights = append(u.Rights, strings.ReplaceAll(p[2], `\_`, "_"))
			}
		}
		d.Users = append(d.Users, u)
	}
	for _, l := range lines(s["acl"]) {
		if f := strings.Fields(l); len(f) > 1 && f[0] == "user" {
			d.Users = append(d.Users, DBUser{Name: f[1], Rights: slices.DeleteFunc(f[2:], func(x string) bool { return x[0] == '#' }), System: f[1] == "default"})
		}
	}
	if j := strings.TrimSpace(s["json"]); j != "" {
		var m struct {
			D []struct {
				N string
				S int64
			}
			U []struct {
				N string
				R []string
			}
		}
		_ = json.Unmarshal([]byte(j), &m)
		for _, x := range m.D {
			d.Databases = append(d.Databases, Database{Name: x.N, Size: x.S, System: slices.Contains(system, x.N)})
		}
		for _, x := range m.U {
			d.Users = append(d.Users, DBUser{Name: x.N, Rights: append([]string{}, x.R...)})
		}
	}
	return d, nil
}

// DatabaseChange makes or removes a database or a user.
type DatabaseChange struct {
	Action   string `json:"action"` // create, drop, user, password, dropuser
	Database string `json:"database"`
	User     string `json:"user"`
	Host     string `json:"host"` // MySQL: % from everywhere, localhost
	Password string `json:"password"`
}

// ChangeDatabase does it. Names are checked and the password travels as input, never as part
// of a command line.
func ChangeDatabase(ctx context.Context, h Host, engine string, c DatabaseChange) error {
	if err := checkEngine(engine); err != nil {
		return err
	}
	if c.Database != "" && !dbNameRE.MatchString(c.Database) || c.User != "" && !dbNameRE.MatchString(c.User) {
		return invalidf("a name has letters, digits, dashes and underscores")
	}
	if c.Host == "" {
		c.Host = "localhost"
	}
	if !dbHostRE.MatchString(c.Host) {
		return invalidf("%q is not where a user can come from", c.Host)
	}
	if strings.ContainsAny(c.Password, "\x00\r\n\\") {
		return invalidf("the password is one line, without a backslash")
	}
	switch c.Action {
	case "create", "drop":
		if c.Database == "" {
			return invalidf("name the database")
		}
	case "user", "password":
		if c.User == "" || len(c.Password) < 8 {
			return invalidf("a user has a name and a password of at least 8 characters")
		}
	case "dropuser":
		if c.User == "" {
			return invalidf("name the user")
		}
	default:
		return invalidf("a database server does not know %q", c.Action)
	}
	pass := strings.ReplaceAll(c.Password, "'", "''")
	var sql, run1 string
	switch engine {
	case "mysql":
		who := "'" + c.User + "'@'" + c.Host + "'"
		run1 = `my`
		switch c.Action {
		case "create":
			sql = "CREATE DATABASE `" + c.Database + "` CHARACTER SET utf8mb4;"
		case "drop":
			sql = "DROP DATABASE `" + c.Database + "`;"
		case "user":
			sql = "CREATE USER " + who + " IDENTIFIED BY '" + pass + "';"
			if c.Database != "" {
				sql += "GRANT ALL ON `" + strings.ReplaceAll(c.Database, "_", `\_`) + "`.* TO " + who + ";"
			}
		case "password":
			sql = "ALTER USER " + who + " IDENTIFIED BY '" + pass + "';"
		case "dropuser":
			sql = "DROP USER " + who + ";"
		}
	case "postgresql":
		run1 = `pg -q`
		u, d := `"`+c.User+`"`, `"`+c.Database+`"`
		switch c.Action {
		case "create":
			sql = "CREATE DATABASE " + d + map[bool]string{true: " OWNER " + u}[c.User != ""] + ";"
		case "drop":
			sql = "DROP DATABASE " + d + ";"
		case "user":
			sql = "CREATE ROLE " + u + " LOGIN PASSWORD '" + pass + "';"
			if c.Database != "" {
				sql += "\nALTER DATABASE " + d + " OWNER TO " + u + ";"
			}
		case "password":
			sql = "ALTER ROLE " + u + " PASSWORD '" + pass + "';"
		case "dropuser":
			sql = "DROP ROLE " + u + ";"
		}
	case "mongodb":
		run1 = `mgf`
		p, _ := json.Marshal(c.Password)
		db := c.Database
		if db == "" {
			db = "admin"
		}
		switch c.Action {
		case "create":
			return invalidf("MongoDB makes a database by itself when something is written to it")
		case "drop":
			sql = `db.getSiblingDB("` + c.Database + `").dropDatabase()`
		case "user":
			sql = `db.getSiblingDB("admin").createUser({user:"` + c.User + `",pwd:` + string(p) + `,roles:[{role:"` + map[bool]string{true: "readWriteAnyDatabase", false: "readWrite"}[c.Database == ""] + `",db:"` + db + `"}]})`
		case "password":
			sql = `db.getSiblingDB("admin").changeUserPassword("` + c.User + `",` + string(p) + `)`
		case "dropuser":
			sql = `db.getSiblingDB("admin").dropUser("` + c.User + `")`
		}
	case "redis":
		if c.Action == "drop" {
			if _, err := strconv.Atoi(c.Database); err != nil {
				return invalidf("Redis numbers its databases")
			}
			_, err := sh(ctx, h, dbScript+`rd -n "$1" flushdb >&2`, c.Database)
			return err
		}
		if strings.ContainsAny(c.Password, " \"'") {
			return invalidf("a password for Redis has no spaces or quotes")
		}
		run1 = `f() { o=$(rd); echo "$o" >&2; case $o in *ERR*|*NOAUTH*) return 1 ;; esac; rd acl save >/dev/null 2>&1 || rd config rewrite >/dev/null 2>&1; true; }; f`
		switch c.Action {
		case "user":
			sql = "ACL SETUSER " + c.User + " on >" + c.Password + " ~* &* +@all -@admin -@dangerous"
		case "password":
			sql = "ACL SETUSER " + c.User + " resetpass >" + c.Password
		case "dropuser":
			sql = "ACL DELUSER " + c.User
		default:
			return invalidf("Redis has its databases already")
		}
	}
	_, err := run(ctx, h, []byte(sql+"\n"), dbScript+run1)
	return err
}

// Query runs statements as the administrator; at most 500 rows come back.
func Query(ctx context.Context, h Host, engine, database, text string) (Rows, error) {
	r := Rows{Columns: []string{}, Rows: [][]string{}}
	if err := checkEngine(engine); err != nil {
		return r, err
	}
	if strings.TrimSpace(text) == "" || len(text) > 200000 {
		return r, invalidf("write the statement to run")
	}
	if database != "" && !dbNameRE.MatchString(database) {
		return r, invalidf("%q is not a database", database)
	}
	script := map[string]string{
		"mysql":      `my -B ${1:+-D "$1"}`,
		"postgresql": `pg --csv -P null='\N' -d "${1:-postgres}"`,
		"redis":      `rd ${1:+-n "$1"}`,
		"mongodb":    `mg "${1:-test}" --eval "$(cat)"`,
	}[engine]
	out, err := run(ctx, h, []byte(text+"\n"), dbScript+`o=$(mktemp); e=$(mktemp); `+script+` >"$o" 2>"$e"; c=$?; head -c 1500000 "$o"; cat "$e" >&2; rm -f "$o" "$e"; exit $c`, database)
	if err != nil {
		return r, err
	}
	switch engine {
	case "mysql":
		for i, l := range lines(string(out)) {
			f := strings.Split(l, "\t")
			for j := range f {
				f[j] = strings.NewReplacer(`\n`, "\n", `\t`, "\t", `\\`, `\`).Replace(f[j])
			}
			switch {
			case i == 0:
				r.Columns = f
			case len(r.Rows) < 500:
				r.Rows = append(r.Rows, f)
			default:
				r.More = true
			}
		}
	case "postgresql":
		c := csv.NewReader(strings.NewReader(string(out)))
		c.FieldsPerRecord, c.LazyQuotes = -1, true
		for {
			f, err := c.Read()
			if err != nil {
				if err != io.EOF {
					r.More = true
				}
				break
			}
			if len(r.Columns) == 0 {
				r.Columns = f
			} else if len(r.Rows) < 500 {
				r.Rows = append(r.Rows, f)
			} else {
				r.More = true
				break
			}
		}
		if len(r.Columns) == 1 && len(r.Rows) == 0 { // CREATE TABLE and the like answer with their name
			r.Text, r.Columns = r.Columns[0], []string{}
		}
	default:
		r.Text = string(out)
	}
	return r, nil
}

// ServersIn names the database servers that are installed and can be dumped. A client without
// a server does not count.
func ServersIn(ctx context.Context, h Host) ([]string, error) {
	out, err := sh(ctx, h, `PATH=$PATH:/usr/sbin:/usr/libexec:/usr/local/sbin
{ command -v mariadbd || command -v mysqld; } >/dev/null && echo mysql
{ command -v postgres || ls -d /usr/lib/postgresql/*/bin/postgres /usr/pgsql-*/bin/postgres /usr/libexec/postgresql*/postgres 2>/dev/null | grep -q .; } >/dev/null && echo postgresql
command -v mongod >/dev/null && echo mongodb
true`)
	return lines(string(out)), err
}

// TablesOf lists the tables of a database (MongoDB: its collections), PostgreSQL's with their
// schema.
func TablesOf(ctx context.Context, h Host, engine, database string) ([]string, error) {
	if !dbNameRE.MatchString(database) {
		return nil, invalidf("%q is not a database", database)
	}
	script, ok := map[string]string{
		"mysql":      `my -NBe 'show full tables' "$1" | sed -n 's/\tBASE TABLE$//p'`,
		"postgresql": `pg -d "$1" -Atc "select n.nspname||'.'||c.relname from pg_class c join pg_namespace n on n.oid=c.relnamespace where c.relkind in ('r','p') and n.nspname not in ('pg_catalog','information_schema') and n.nspname not like 'pg_toast%' order by 1"`,
		"mongodb":    `mg "$1" --eval 'db.getCollectionNames().join("\n")'`,
	}[engine]
	if !ok {
		return nil, notFoundf("%q has no tables", engine)
	}
	out, err := sh(ctx, h, dbScript+script, database)
	t := lines(string(out))
	return t, err
}

// checkTable refuses names that could be taken for something else than a table.
func checkTable(engine, t string) error {
	bad := t == "" || len(t) > 130 || t[0] == '-' || strings.ContainsFunc(t, func(r rune) bool { return r < ' ' || strings.ContainsRune("\"'`\\*?", r) })
	if bad || engine == "postgresql" && !strings.Contains(t, ".") {
		return invalidf("%q is not a table that can be taken out by itself; take the whole database", t)
	}
	return nil
}

// Dump streams a database as SQL (or MongoDB's archive), compressed.
func Dump(ctx context.Context, h Host, engine, database string, w io.Writer) error {
	return DumpTable(ctx, h, engine, database, "", w)
}

// DumpTable is Dump for one table ("" for all).
func DumpTable(ctx context.Context, h Host, engine, database, table string, w io.Writer) error {
	if engine != "mysql" && engine != "postgresql" && engine != "mongodb" {
		return invalidf("copy the data file of Redis instead: /var/lib/redis/dump.rdb")
	}
	if !dbNameRE.MatchString(database) {
		return invalidf("%q is not a database", database)
	}
	args := []string{database}
	if table != "" {
		if err := checkTable(engine, table); err != nil {
			return err
		}
		if engine == "postgresql" { // a pattern for pg_dump, unless quoted
			schema, name, _ := strings.Cut(table, ".")
			table = `"` + schema + `"."` + name + `"`
		}
		args = append(args, table)
	}
	return pipe(ctx, h, dbScript+`f=$(mktemp) || exit 1; trap 'rm -f "$f"' EXIT
`+map[string]string{
		"mysql":      `c=$(command -v mariadb-dump || command -v mysqldump) || exit 44; "$c" --single-transaction --triggers $([ $# = 1 ] && echo --routines --events) "$@" >"$f"`,
		"postgresql": `aspg pg_dump ${2:+--table="$2"} "$1" >"$f"`,
		"mongodb":    `mongodump --quiet --archive --db "$1" ${2:+--collection "$2"} >"$f"`,
	}[engine]+` || exit 1
gzip -c "$f"`, w, args...)
}

// Restore runs a dump into a database; it may be compressed.
func Restore(ctx context.Context, h Host, engine, database, file string) error {
	if engine != "mysql" && engine != "postgresql" && engine != "mongodb" {
		return invalidf("Redis reads its data file when it starts")
	}
	if !dbNameRE.MatchString(database) {
		return invalidf("%q is not a database", database)
	}
	if err := checkPath(file); err != nil {
		return err
	}
	_, err := sh(ctx, h, dbScript+`[ -f "$2" ] || { echo "$2 is not on the server." >&2; exit 44; }; r() { case "$(head -c2 "$2" | od -An -tx1 | tr -d ' ')" in 1f8b) gzip -dc "$2" ;; *) cat "$2" ;; esac; }
r "$1" "$2" | `+map[string]string{"mysql": `my "$1"`, "postgresql": `pg -q -1 -d "$1" >/dev/null`, "mongodb": `mongorestore --quiet --archive --nsInclude "$1.*"`}[engine], database, file)
	return err
}
