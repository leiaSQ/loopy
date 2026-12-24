// Package tns resolves aliases from Oracle's tnsnames.ora into connect descriptors, for
// drivers that take a descriptor but do not read the file themselves.
package tns

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// File is a parsed tnsnames.ora with everything it includes, plus the two sqlnet.ora
// settings that affect how a name is looked up.
type File struct {
	Path    string
	entries map[string]string // upper-case alias -> value as written
	clash   map[string]bool   // aliases defined more than once, differently
	domain  string            // NAMES.DEFAULT_DOMAIN, upper case
	ldap    bool              // NAMES.DIRECTORY_PATH mentions LDAP
}

// Dir finds the directory holding tnsnames.ora: dir if given, else $TNS_ADMIN, else
// $ORACLE_HOME/network/admin.
func Dir(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	if d := os.Getenv("TNS_ADMIN"); d != "" {
		return d, nil
	}
	if d := os.Getenv("ORACLE_HOME"); d != "" {
		return filepath.Join(d, "network", "admin"), nil
	}
	return "", errors.New("no tnsnames.ora directory: give -tns-admin DIR or set TNS_ADMIN")
}

// Load reads dir/tnsnames.ora, and dir/sqlnet.ora if there is one.
func Load(dir string) (*File, error) {
	f := &File{Path: filepath.Join(dir, "tnsnames.ora"), entries: map[string]string{}, clash: map[string]bool{}}
	if err := f.read(f.Path, 0); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "sqlnet.ora"))
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	} else if err != nil {
		return nil, err
	}
	params, err := split(string(b))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "sqlnet.ora"), err)
	}
	for _, p := range params {
		switch strings.ToUpper(p.name) {
		case "NAMES.DEFAULT_DOMAIN":
			f.domain = strings.ToUpper(unquote(p.value))
		case "NAMES.DIRECTORY_PATH":
			f.ldap = strings.Contains(strings.ToUpper(p.value), "LDAP")
		}
	}
	return f, nil
}

func (f *File) read(path string, depth int) error {
	if depth > 8 {
		return fmt.Errorf("%s: IFILE includes nest too deeply", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	params, err := split(string(b))
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for _, p := range params {
		if strings.EqualFold(p.name, "IFILE") {
			inc := unquote(p.value)
			if !filepath.IsAbs(inc) {
				inc = filepath.Join(filepath.Dir(path), inc)
			}
			if err := f.read(inc, depth+1); err != nil {
				return err
			}
			continue
		}
		for name := range strings.SplitSeq(p.name, ",") {
			name = strings.ToUpper(strings.TrimSpace(name))
			if name == "" {
				continue
			}
			if old, ok := f.entries[name]; ok && old != p.value {
				f.clash[name] = true
			}
			f.entries[name] = p.value
		}
	}
	return nil
}

// Aliases lists every name defined, sorted, in upper case.
func (f *File) Aliases() []string {
	out := make([]string, 0, len(f.entries))
	for a := range f.entries {
		out = append(out, a)
	}
	slices.Sort(out)
	return out
}

// Resolve returns alias's connect descriptor on one line. As in Oracle's client, names
// ignore case and an unqualified one is tried in the default domain first.
func (f *File) Resolve(alias string) (string, error) {
	name := strings.ToUpper(strings.TrimSpace(alias))
	if f.domain != "" && !strings.Contains(name, ".") {
		if _, ok := f.entries[name+"."+f.domain]; ok {
			name += "." + f.domain
		}
	}
	v, ok := f.entries[name]
	if !ok {
		msg := fmt.Sprintf("no alias %q in %s (have: %s)", alias, f.Path, strings.Join(f.Aliases(), ", "))
		if f.ldap {
			msg += "; sqlnet.ora also allows LDAP naming, which loopy does not support: copy the alias's descriptor into tnsnames.ora"
		}
		return "", errors.New(msg)
	}
	if f.clash[name] {
		return "", fmt.Errorf("%s defines %s more than once, differently; remove one", f.Path, name)
	}
	if !strings.HasPrefix(v, "(") {
		return "", fmt.Errorf("%s: %s is not a (DESCRIPTION=...) entry", f.Path, name)
	}
	n, rest, err := parseNode(v)
	if err != nil {
		return "", fmt.Errorf("%s: %s: %w", f.Path, name, err)
	}
	if strings.TrimSpace(rest) != "" {
		return "", fmt.Errorf("%s: %s: unexpected %q after the descriptor", f.Path, name, strings.TrimSpace(rest))
	}
	var b strings.Builder
	n.write(&b)
	return b.String(), nil
}

// param is one top-level "name = value" of an Oracle Net file.
type param struct{ name, value string }

// split cuts an Oracle Net file into its parameters. A value is a balanced
// parenthesised group, over any number of lines, or else the rest of its line. Quoted
// text can hold parentheses and #.
func split(s string) ([]param, error) {
	s = uncomment(s)
	var out []param
	for i := 0; ; {
		for i < len(s) && isSpace(s[i]) {
			i++
		}
		if i == len(s) {
			return out, nil
		}
		line := 1 + strings.Count(s[:i], "\n")
		eq := strings.IndexByte(s[i:], '=')
		if eq < 0 || strings.ContainsAny(s[i:i+eq], "()") {
			return nil, fmt.Errorf("line %d: expected NAME = value (is a parenthesis missing or extra above?)", line)
		}
		p := param{name: strings.TrimSpace(s[i : i+eq])}
		i += eq + 1
		j := i
		for j < len(s) && isSpace(s[j]) {
			j++
		}
		if j < len(s) && s[j] == '(' {
			n := balanced(s[j:])
			if n < 0 {
				return nil, fmt.Errorf("line %d: %s: unbalanced parentheses", line, p.name)
			}
			p.value, i = s[j:j+n], j+n
		} else {
			end := strings.IndexByte(s[i:], '\n')
			if end < 0 {
				end = len(s) - i
			}
			p.value, i = strings.TrimSpace(s[i:i+end]), i+end
		}
		out = append(out, p)
	}
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }

// uncomment blanks everything from an unquoted # to the end of its line.
func uncomment(s string) string {
	b := []byte(strings.TrimPrefix(s, "\ufeff"))
	quoted, comment := false, false
	for i, c := range b {
		switch {
		case c == '\n':
			quoted, comment = false, false
		case comment:
			b[i] = ' '
		case c == '"':
			quoted = !quoted
		case c == '#' && !quoted:
			comment = true
			b[i] = ' '
		}
	}
	return string(b)
}

// balanced is the length of the parenthesised group s starts with, or -1.
func balanced(s string) int {
	depth, quoted := 0, false
	for i := range len(s) {
		switch c := s[i]; {
		case c == '"':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// node is one (KEY=value) or (KEY=(...)(...)) of a descriptor.
type node struct {
	key, value string
	kids       []*node
}

func parseNode(s string) (*node, string, error) {
	n := balanced(s)
	eq := strings.IndexByte(s, '=')
	if n < 0 || eq < 0 || eq > n {
		return nil, "", fmt.Errorf("expected (KEY=value) at %.40q", s)
	}
	out := &node{key: strings.TrimSpace(s[1:eq])}
	in, rest := strings.TrimSpace(s[eq+1:n-1]), s[n:]
	if !strings.HasPrefix(in, "(") {
		out.value = unquote(in)
		return out, rest, nil
	}
	for in != "" {
		if in[0] != '(' {
			return nil, "", fmt.Errorf("expected (KEY=value) at %.40q", in)
		}
		k, r, err := parseNode(in)
		if err != nil {
			return nil, "", err
		}
		out.kids = append(out.kids, k)
		in = strings.TrimSpace(r)
	}
	return out, rest, nil
}

// addressKeys are the parts of an ADDRESS go-ora understands. It skips an address that
// has any other, such as SEND_BUF_SIZE, and then reports that there is no address.
var addressKeys = []string{"PROTOCOL", "HOST", "PORT", "COMMUNITY"}

func (n *node) write(b *strings.Builder) {
	b.WriteString("(" + n.key + "=" + n.value)
	for _, k := range n.kids {
		if strings.EqualFold(n.key, "ADDRESS") && !slices.Contains(addressKeys, strings.ToUpper(k.key)) {
			continue
		}
		k.write(b)
	}
	b.WriteByte(')')
}

// unquote drops the double quotes around a value, as Oracle's own client does before
// connecting; the listener refuses a descriptor that still has them.
func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' && !strings.ContainsAny(s, "()") {
		return s[1 : len(s)-1]
	}
	return s
}
