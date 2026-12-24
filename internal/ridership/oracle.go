package ridership

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	_ "github.com/sijms/go-ora/v2" // registers "oracle"
)

// The only file that knows the Oracle driver. go-ora is pure Go, so the machine doing
// the pull needs no Oracle client. It is held at v2.9.0: v3.0.1 has an open report of
// failing on 19c servers where v2 connects (sijms/go-ora#795).

// DB is a login to the ridership database.
type DB struct {
	db   *sql.DB
	hide *strings.Replacer // takes the password out of driver errors
}

// Open connects to a connect descriptor (see package tns) and logs in.
func Open(ctx context.Context, descriptor, user, password string) (*DB, error) {
	d := &DB{hide: redactor(password)}
	var err error
	if d.db, err = sql.Open("oracle", dsn(descriptor, user, password)); err != nil {
		return nil, d.clean(err)
	}
	d.db.SetMaxOpenConns(1)
	if err := d.db.PingContext(ctx); err != nil {
		d.db.Close()
		return nil, d.clean(err)
	}
	return d, nil
}

func (d *DB) Close() error { return d.db.Close() }

// dsn builds go-ora's URL by hand: its own BuildJDBC splits values at commas, which
// descriptors can contain.
func dsn(descriptor, user, password string) string {
	q := url.Values{
		"connStr":         {descriptor},
		"CONNECT TIMEOUT": {"15"},
		// Not the default 25, at which v2.9.0 fails after 25 narrow rows (sijms/go-ora#808).
		"PREFETCH_ROWS": {"500"},
	}
	u := url.URL{Scheme: "oracle", User: url.UserPassword(user, password), Host: ":0", Path: "/", RawQuery: q.Encode()}
	return u.String()
}

func redactor(password string) *strings.Replacer {
	if password == "" {
		return strings.NewReplacer()
	}
	_, inURL, _ := strings.Cut(url.UserPassword("", password).String(), ":")
	return strings.NewReplacer(inURL, "[password]", password, "[password]", url.QueryEscape(password), "[password]")
}

func (d *DB) clean(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	return errors.New(d.hide.Replace(err.Error()))
}

// Version is the server's own description of itself.
func (d *DB) Version(ctx context.Context) (string, error) {
	var s string
	err := d.db.QueryRowContext(ctx, "SELECT banner FROM v$version WHERE ROWNUM = 1").Scan(&s)
	return s, d.clean(err)
}

// Pull runs a query from Config.SQL and returns its rows. skipped counts rows with an
// empty stop, route or count, such as riders the counters could not place at a stop.
func (d *DB) Pull(ctx context.Context, query string) (rows []Row, skipped int, err error) {
	rs, err := d.db.QueryContext(ctx, query)
	if err != nil {
		return nil, 0, d.clean(err)
	}
	defer rs.Close()
	cols, err := rs.Columns()
	if err != nil {
		return nil, 0, d.clean(err)
	}
	at, err := columnIndex(cols)
	if err != nil {
		return nil, 0, fmt.Errorf("the query's result has %w", err)
	}
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rs.Next() {
		if err := rs.Scan(ptrs...); err != nil {
			return nil, 0, d.clean(err)
		}
		r, ok, err := toRow(vals, at)
		if err != nil {
			return nil, 0, err
		}
		if !ok {
			skipped++
			continue
		}
		rows = append(rows, r)
	}
	return rows, skipped, d.clean(rs.Err())
}

func toRow(vals []any, at [4]int) (r Row, ok bool, err error) {
	var s [4]string
	for i, c := range at {
		if s[i] = text(vals[c]); s[i] == "" {
			return r, false, nil
		}
	}
	var err1, err2 error
	r.Stop, r.Route = s[0], s[1]
	r.Ons, err1 = strconv.ParseFloat(s[2], 64)
	r.Offs, err2 = strconv.ParseFloat(s[3], 64)
	if err := errors.Join(err1, err2); err != nil {
		return r, false, fmt.Errorf("stop %s, route %s: %w", r.Stop, r.Route, err)
	}
	return r, true, nil
}

// text renders a scanned value. Floats are written in full: Go's default would turn the
// numeric stop 1001234 into 1.001234e+06, which matches nothing.
func text(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case []byte:
		return strings.TrimSpace(string(v))
	case time.Time:
		return v.Format(time.DateOnly)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

// Column is one column of a table, for Describe.
type Column struct{ Name, Type, Null string }

// Describe lists the columns of [SCHEMA.]TABLE, following a synonym if that is what the
// name is. It returns the full name of the table found.
func (d *DB) Describe(ctx context.Context, table string) (string, []Column, error) {
	owner, name, ok := strings.Cut(table, ".")
	if !ok {
		owner, name = "", table
	}
	if strings.Contains(name, "@") {
		return "", nil, errors.New("tables over a database link cannot be described")
	}
	owner, name = dictName(owner), dictName(name)
	if owner == "" {
		if err := d.db.QueryRowContext(ctx, "SELECT SYS_CONTEXT('USERENV', 'CURRENT_SCHEMA') FROM dual").Scan(&owner); err != nil {
			return "", nil, d.clean(err)
		}
	}
	cols, err := d.columns(ctx, owner, name)
	if err != nil {
		return "", nil, err
	}
	if len(cols) == 0 {
		// The schema's own synonym comes before a public one.
		err := d.db.QueryRowContext(ctx, `SELECT table_owner, table_name FROM (
			SELECT table_owner, table_name FROM all_synonyms
			WHERE synonym_name = :1 AND owner IN (:2, 'PUBLIC') AND table_owner IS NOT NULL
			ORDER BY CASE owner WHEN 'PUBLIC' THEN 1 ELSE 0 END) WHERE ROWNUM = 1`, name, owner).Scan(&owner, &name)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil, fmt.Errorf("no table, view or synonym %s that this login can see; try SCHEMA.TABLE", table)
		}
		if err != nil {
			return "", nil, d.clean(err)
		}
		if cols, err = d.columns(ctx, owner, name); err != nil {
			return "", nil, err
		}
		if len(cols) == 0 {
			return "", nil, fmt.Errorf("%s is a synonym for %s.%s, which this login cannot see", table, owner, name)
		}
	}
	return owner + "." + name, cols, nil
}

// dictName is a name as the data dictionary has it: upper case unless quoted.
func dictName(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return strings.ToUpper(s)
}

func (d *DB) columns(ctx context.Context, owner, table string) ([]Column, error) {
	rs, err := d.db.QueryContext(ctx, `SELECT column_name, data_type, data_length, data_precision, data_scale, nullable
		FROM all_tab_columns WHERE owner = :1 AND table_name = :2 ORDER BY column_id`, owner, table)
	if err != nil {
		return nil, d.clean(err)
	}
	defer rs.Close()
	var out []Column
	for rs.Next() {
		var v [6]any
		if err := rs.Scan(&v[0], &v[1], &v[2], &v[3], &v[4], &v[5]); err != nil {
			return nil, d.clean(err)
		}
		c := Column{Name: text(v[0]), Type: text(v[1]), Null: text(v[5])}
		switch {
		case strings.Contains(c.Type, "CHAR") || c.Type == "RAW":
			c.Type += "(" + text(v[2]) + ")"
		case c.Type == "NUMBER" && text(v[3]) != "":
			c.Type += "(" + text(v[3]) + "," + text(v[4]) + ")"
		}
		out = append(out, c)
	}
	return out, d.clean(rs.Err())
}
