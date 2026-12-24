package tns

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

const sample = `# production (do not edit
PROD, prod_alt.example.com =
  (DESCRIPTION =
    (ADDRESS_LIST =
      (ADDRESS = (PROTOCOL = TCP)(HOST = db1.example.com)(PORT = 1521)(SEND_BUF_SIZE=1000))  # primary)
      (ADDRESS = (PROTOCOL = TCP)(HOST = db2.example.com)(PORT = 1522))
    )
    (CONNECT_DATA = (SERVER = DEDICATED)(SERVICE_NAME = "ride.svc"))
  )

ifile = more.ora
`

func TestResolve(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "tnsnames.ora", sample)
	write(t, dir, "more.ora", "Dev.World=(DESCRIPTION=(ADDRESS=(PROTOCOL=TCPS)(HOST=d)(PORT=2484))(CONNECT_DATA=(SID=DEV))(SECURITY=(SSL_SERVER_CERT_DN=\"CN=a, O=b\")))\r\n")
	write(t, dir, "sqlnet.ora", "NAMES.DIRECTORY_PATH= (TNSNAMES, LDAP)\nNAMES.DEFAULT_DOMAIN = world\n")
	f, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"DEV.WORLD", "PROD", "PROD_ALT.EXAMPLE.COM"}; !slices.Equal(f.Aliases(), want) {
		t.Errorf("aliases %v, want %v", f.Aliases(), want)
	}
	prod := "(DESCRIPTION=(ADDRESS_LIST=(ADDRESS=(PROTOCOL=TCP)(HOST=db1.example.com)(PORT=1521))(ADDRESS=(PROTOCOL=TCP)(HOST=db2.example.com)(PORT=1522)))(CONNECT_DATA=(SERVER=DEDICATED)(SERVICE_NAME=ride.svc)))"
	for alias, want := range map[string]string{
		"prod":                 prod,
		"Prod_Alt.Example.com": prod,
		"dev":                  "(DESCRIPTION=(ADDRESS=(PROTOCOL=TCPS)(HOST=d)(PORT=2484))(CONNECT_DATA=(SID=DEV))(SECURITY=(SSL_SERVER_CERT_DN=CN=a, O=b)))",
	} {
		if got, err := f.Resolve(alias); err != nil || got != want {
			t.Errorf("Resolve(%q) = %q, %v\nwant %q", alias, got, err, want)
		}
	}
	_, err = f.Resolve("nope")
	if err == nil || !strings.Contains(err.Error(), "PROD") || !strings.Contains(err.Error(), "LDAP") {
		t.Errorf("unknown alias: %v; want the known aliases and an LDAP hint", err)
	}
}

func TestBadFiles(t *testing.T) {
	for name, c := range map[string]struct{ body, want string }{
		"unbalanced": {"\nA = (DESCRIPTION=(ADDRESS=(HOST=x))\n", "line 2"},
		"extra":      {"A = (DESCRIPTION=(HOST=x)))\nB = (DESCRIPTION=(HOST=y))\n", "line 1"},
		"clash":      {"A=(DESCRIPTION=(HOST=x))\na=(DESCRIPTION=(HOST=y))\n", "more than once"},
		"ifile loop": {"IFILE=tnsnames.ora\n", "nest"},
		"easy":       {"A=host:1521/svc\n", "DESCRIPTION"},
	} {
		dir := t.TempDir()
		write(t, dir, "tnsnames.ora", c.body)
		f, err := Load(dir)
		if err == nil {
			_, err = f.Resolve("A")
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}
