package ridership

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/sijms/go-ora/v2/configurations"
)

const desc = "(DESCRIPTION=(ADDRESS=(PROTOCOL=TCP)(HOST=db.example.com)(PORT=1525))(CONNECT_DATA=(SERVICE_NAME=ride.svc))(SECURITY=(SSL_SERVER_CERT_DN=CN=a, O=b)))"

// The driver must get back exactly the login and descriptor put into its URL.
func TestDSNRoundTrip(t *testing.T) {
	for _, pw := range []string{"plain", "p@ss:w/rd?&=#%", "a+b c,d;e", `q"uo'te\`, "é%41"} {
		c, err := configurations.ParseConfig(dsn(desc, "me_user", pw))
		if err != nil {
			t.Errorf("%q: %v", pw, err)
			continue
		}
		if c.UserID != "me_user" || c.DatabaseInfo.Password != pw {
			t.Errorf("%q: driver got %q / %q", pw, c.UserID, c.DatabaseInfo.Password)
		}
		if len(c.Servers) != 1 || c.Servers[0].Addr != "db.example.com" || c.Servers[0].Port != 1525 || c.ServiceName != "ride.svc" {
			t.Errorf("%q: driver got servers %+v, service %q", pw, c.Servers, c.ServiceName)
		}
		if c.ConnectionData() != desc || c.PrefetchRows != 500 || c.ConnectTimeout != 15*time.Second {
			t.Errorf("%q: driver got %q, prefetch %d, timeout %s", pw, c.ConnectionData(), c.PrefetchRows, c.ConnectTimeout)
		}
		if got := redactor(pw).Replace("cannot use " + dsn(desc, "me_user", pw) + " or " + pw); strings.Contains(got, pw) || !strings.Contains(got, "me_user:[password]@") {
			t.Errorf("%q: not redacted: %s", pw, got)
		}
	}
}

func TestOpenFailure(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	l.Close()
	_, err = Open(context.Background(), "(DESCRIPTION=(ADDRESS=(PROTOCOL=TCP)(HOST=127.0.0.1)(PORT="+port+"))(CONNECT_DATA=(SERVICE_NAME=x)))", "u", "s3cret")
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("closed port: %v", err)
	}
}

func day(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return d
}

func TestSQL(t *testing.T) {
	from, to := day("2026-09-01"), day("2026-09-30")
	sql := func(q string, from, to time.Time) (string, error) {
		return (&Config{Query: strings.Split(q, "\n")}).SQL(from, to)
	}
	q := "-- it's :ignored; here\nWITH d AS (SELECT ':x;' s FROM t)\nSELECT * FROM d WHERE a >= :FROM_DATE AND b < :to_date + 1 AND c >= :from_date;"
	want := "-- it's :ignored; here\nWITH d AS (SELECT ':x;' s FROM t)\nSELECT * FROM d WHERE a >= DATE '2026-09-01' AND b < DATE '2026-09-30' + 1 AND c >= DATE '2026-09-01'"
	if got, err := sql(q, from, to); err != nil || got != want {
		t.Errorf("got %q, %v", got, err)
	}
	none := time.Time{}
	for _, c := range []struct {
		q        string
		from, to time.Time
		want     string
	}{
		{"", none, none, "empty"},
		{"/* SELECT */ DELETE FROM t", none, none, "DELETE"},
		{"SELECT 1 FROM t; DROP TABLE t", none, none, "more than one"},
		{"SELECT 1 FROM YOUR_TABLE", none, none, "placeholders"},
		{"SELECT 1 FROM t WHERE x = :id", none, none, ":id"},
		{"SELECT 1 FROM t WHERE x = :from_date", none, none, "-from"},
		{"SELECT 1 FROM t", from, none, "no effect"},
		{"SELECT :from_date, :to_date FROM t", to, from, "before"},
	} {
		if _, err := sql(c.q, c.from, c.to); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want %q", c.q, err, c.want)
		}
	}
}

// Every query in the starter file must pass once its placeholders are filled in.
func TestExampleQueries(t *testing.T) {
	var ex struct {
		Config
		Examples map[string][]string `json:"_examples"`
	}
	if err := json.Unmarshal([]byte(strings.ReplaceAll(Example, "YOUR_", "MY_")), &ex); err != nil {
		t.Fatal(err)
	}
	ex.Examples["main"] = ex.Query
	for name, q := range ex.Examples {
		from, to := day("2026-09-01"), day("2026-09-30")
		if !strings.Contains(strings.Join(q, " "), ":from_date") {
			from, to = time.Time{}, time.Time{}
		}
		if _, err := (&Config{Query: q}).SQL(from, to); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestToRow(t *testing.T) {
	at, err := columnIndex([]string{"offs", "ROUTE", "Extra", "stop", "Ons"})
	if err != nil {
		t.Fatal(err)
	}
	r, ok, err := toRow([]any{int64(3), "A40 ", nil, float64(1001234), "12.5"}, at)
	if want := (Row{"1001234", "A40", Count{12.5, 3}}); err != nil || !ok || r != want {
		t.Errorf("got %+v %v %v", r, ok, err)
	}
	if _, ok, err := toRow([]any{int64(3), "A40", nil, nil, "1"}, at); ok || err != nil {
		t.Errorf("a NULL stop should be skipped, got ok=%v err=%v", ok, err)
	}
	if _, _, err := toRow([]any{"x", "A40", nil, "1", "1"}, at); err == nil {
		t.Error("a non-numeric count should fail")
	}
	if _, err := columnIndex([]string{"STOP", "ONS", "OFFS"}); err == nil || !strings.Contains(err.Error(), "ROUTE") {
		t.Errorf("missing column: %v", err)
	}
}

func TestFileRoundTripAndLatest(t *testing.T) {
	data := t.TempDir()
	rows := []Row{{"2", "A", Count{1, 2}}, {"1", "A", Count{0, 3.25}}}
	save := func(name string, demo bool) string {
		p := filepath.Join(Dir(data), name)
		if err := (&Table{Source: "somewhere,\nweekday", Demo: demo, Rows: rows}).Write(p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	demo := save("demo.csv", true)
	if got := Latest(data); got != "" {
		t.Errorf("Latest picked %s; the demo file must never be automatic", got)
	}
	save("2026-09-30.csv", false)
	newest := save("2026-12-01.csv", false)
	if got := Latest(data); got != newest {
		t.Errorf("Latest = %s", got)
	}
	d, err := Read(demo)
	if err != nil || !d.Demo || d.Source != "somewhere, weekday" || len(d.Rows) != 2 || d.Rows[0] != rows[1] {
		t.Errorf("read back %+v, %v", d, err)
	}
	if n, err := Read(newest); err != nil || n.Demo {
		t.Errorf("a pull read back as demo=%v, %v", n.Demo, err)
	}
}

func TestReadRejects(t *testing.T) {
	for body, want := range map[string]string{
		"STOP,ROUTE,ONS,OFFS\n":                   "no ridership rows",
		"STOP,ROUTE,ONS,OFFS\n1,A,1,1\n1,A,2,2\n": "more than once",
		"STOP,ROUTE,ONS,OFFS\n1,A,-1,1\n":         "-1 ons",
		"STOP,ROUTE,ONS,OFFS\n1,A,NaN,1\n":        "NaN",
		"STOP,ONS,OFFS\n1,1,1\n":                  "no ROUTE",
		"STOP,ROUTE,ONS,OFFS\n1,A,,1\n":           "invalid",
	} {
		p := filepath.Join(t.TempDir(), "x.csv")
		os.WriteFile(p, []byte(body), 0o600)
		if _, err := Read(p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", body, err, want)
		}
	}
}

func TestMatch(t *testing.T) {
	f := &gtfs.Feed{Stops: map[string]*gtfs.Stop{"10": {ID: "10", Code: "1000010"}, "20": {ID: "20", Code: "1000020"}}}
	tab := &Table{Rows: []Row{
		{"10", "A", Count{1, 2}}, {"1000020", "A", Count{4, 0}}, {"1000020", "B", Count{8, 0}},
		{"99", "A", Count{16, 1}}, {"98", "C", Count{32, 0}},
	}}
	d, err := tab.Match(f, []string{"A", "B"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Unmatched != 1 || d.UnmatchedRiders != 17 {
		t.Errorf("unmatched %d stops, %v riders; other routes' rows must not count", d.Unmatched, d.UnmatchedRiders)
	}
	if c, ok := d.At("20", "A", "B"); !ok || c.Ons != 12 {
		t.Errorf("At(20) = %v %v", c, ok)
	}
	if _, ok := d.At("10", "B"); ok {
		t.Error("a stop with no figure for the route must not read as zero riders")
	}
	if c := d.Route("A"); c != (Count{5, 2}) {
		t.Errorf("Route(A) = %v", c)
	}
	tab.Rows = append(tab.Rows, Row{"1000010", "A", Count{1, 1}})
	if _, err := tab.Match(f, []string{"A"}); err == nil {
		t.Error("one stop under both identifiers must be an error")
	}
}
