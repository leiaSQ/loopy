package ridership

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// Config is ridership.json: where the ridership table is and the query that reads it.
type Config struct {
	Alias  string   `json:"tns_alias"`
	Source string   `json:"source"` // credited in reports and figures
	Query  []string `json:"query"`  // lines of one SELECT; see Columns for what it returns
}

// Example is the starter ridership.json. Its query is for a table of daily totals; the
// others are kept alongside, in a field loopy ignores.
const Example = `{
  "tns_alias": "YOUR_ALIAS",
  "source": "WMATA APC, average weekday",
  "query": [
    "SELECT stop_id AS STOP, route_id AS ROUTE,",
    "       SUM(boardings) / COUNT(DISTINCT service_date) AS ONS,",
    "       SUM(alightings) / COUNT(DISTINCT service_date) AS OFFS",
    "FROM YOUR_SCHEMA.YOUR_TABLE",
    "WHERE service_date >= :from_date AND service_date < :to_date + 1",
    "  AND TO_CHAR(service_date, 'DY', 'NLS_DATE_LANGUAGE=ENGLISH') NOT IN ('SAT', 'SUN')",
    "GROUP BY stop_id, route_id"
  ],
  "_examples": {
    "table of averages": [
      "SELECT stop_id AS STOP, route_id AS ROUTE, SUM(avg_ons) AS ONS, SUM(avg_offs) AS OFFS",
      "FROM YOUR_SCHEMA.YOUR_TABLE WHERE day_type = 'WEEKDAY' GROUP BY stop_id, route_id"
    ],
    "one row per bus trip per stop, only some buses counted": [
      "SELECT stop_id AS STOP, route_id AS ROUTE, SUM(ons) AS ONS, SUM(offs) AS OFFS FROM (",
      "  SELECT stop_id, route_id, trip_id, AVG(boardings) AS ons, AVG(alightings) AS offs",
      "  FROM YOUR_SCHEMA.YOUR_TABLE",
      "  WHERE service_date >= :from_date AND service_date < :to_date + 1",
      "    AND TO_CHAR(service_date, 'DY', 'NLS_DATE_LANGUAGE=ENGLISH') NOT IN ('SAT', 'SUN')",
      "  GROUP BY stop_id, route_id, trip_id)",
      "GROUP BY stop_id, route_id"
    ]
  }
}
`

// LoadConfig reads path.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no %s; `loopy ridership init` writes a starter", path)
	} else if err != nil {
		return nil, err
	}
	c := &Config{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.Alias == "" || strings.HasPrefix(c.Alias, "YOUR_") {
		return nil, fmt.Errorf("%s: set tns_alias to a name from tnsnames.ora (`loopy ridership aliases` lists them)", path)
	}
	return c, nil
}

// SQL checks the query and fills in its dates. It must be one SELECT (or WITH ...
// SELECT): loopy only ever reads. :from_date and :to_date become DATE literals; a zero
// time means the date was not given.
func (c *Config) SQL(from, to time.Time) (string, error) {
	q := strings.TrimSpace(strings.Join(c.Query, "\n"))
	q = strings.TrimSpace(strings.TrimSuffix(q, ";"))
	code := maskSQL(q)
	words := strings.Fields(strings.ToUpper(code))
	switch {
	case len(words) == 0:
		return "", errors.New("query is empty")
	case words[0] != "SELECT" && words[0] != "WITH":
		return "", fmt.Errorf("query starts with %s; only a SELECT or WITH query is allowed", words[0])
	case strings.Contains(code, ";"):
		return "", errors.New("query has more than one statement")
	case strings.Contains(strings.ToUpper(code), "YOUR_"):
		return "", errors.New("query still has the starter's YOUR_ placeholders")
	}

	var b strings.Builder
	used := map[string]bool{}
	for i := 0; i < len(q); {
		if code[i] != ':' {
			b.WriteByte(q[i])
			i++
			continue
		}
		j := i + 1
		for j < len(code) && isWord(code[j]) {
			j++
		}
		name := strings.ToLower(code[i+1 : j])
		var d time.Time
		switch name {
		case "from_date":
			d = from
		case "to_date":
			d = to
		default:
			return "", fmt.Errorf("query uses :%s; only :from_date and :to_date are filled in", name)
		}
		if d.IsZero() {
			return "", fmt.Errorf("query uses :%s; give -%s YYYY-MM-DD", name, strings.TrimSuffix(name, "_date"))
		}
		used[name] = true
		b.WriteString("DATE '" + d.Format(time.DateOnly) + "'")
		i = j
	}
	if !from.IsZero() && !used["from_date"] || !to.IsZero() && !used["to_date"] {
		return "", errors.New("-from or -to given, but the query does not use :from_date or :to_date, so it would have no effect")
	}
	if !from.IsZero() && !to.IsZero() && to.Before(from) {
		return "", errors.New("-to is before -from")
	}
	return b.String(), nil
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// maskSQL blanks comments, strings and quoted names, keeping every byte's position, so
// the rest can be searched for keywords, binds and semicolons.
func maskSQL(q string) string {
	b := []byte(q)
	blank := func(i, j int) int {
		j = min(j, len(b))
		for k := i; k < j; k++ {
			b[k] = ' '
		}
		return j
	}
	until := func(i int, end string) int {
		if n := strings.Index(q[i:], end); n >= 0 {
			return i + n + len(end)
		}
		return len(q)
	}
	for i := 0; i < len(b); {
		switch {
		case strings.HasPrefix(q[i:], "--"):
			i = blank(i, until(i, "\n"))
		case strings.HasPrefix(q[i:], "/*"):
			i = blank(i, until(i+2, "*/"))
		case q[i] == '\'' || q[i] == '"':
			i = blank(i, until(i+1, q[i:i+1]))
		default:
			i++
		}
	}
	return string(b)
}
