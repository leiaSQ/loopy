package main

import (
	"bytes"
	"flag"
	"strings"
	"testing"
)

// TestHelpTopicsCoverEveryFlag keeps the tiered help honest in both directions: every
// flag of every subcommand is reachable from some topic page, and no topic names a flag
// its command does not define. Without it a new flag would be documented nowhere but
// `loopy -h all`.
func TestHelpTopicsCoverEveryFlag(t *testing.T) {
	type cf struct{ cmd, flag string }
	defined := map[cf]bool{}
	byName := map[string]*command{}
	for _, c := range commands() {
		byName[c.name] = c
		c.fs.VisitAll(func(f *flag.Flag) { defined[cf{c.name, f.Name}] = true })
	}

	covered := map[cf]bool{}
	for _, topic := range helpTopics {
		for _, name := range topic.flags {
			if topic.cmd == "" {
				// A common topic covers the flag on every command that has it.
				found := false
				for c := range byName {
					if defined[cf{c, name}] {
						covered[cf{c, name}] = true
						found = true
					}
				}
				if !found {
					t.Errorf("common topic %q lists -%s, which no command defines", topic.key, name)
				}
				continue
			}
			if byName[topic.cmd] == nil {
				t.Errorf("topic %q documents command %q, which does not exist", topic.key, topic.cmd)
				continue
			}
			if !defined[cf{topic.cmd, name}] {
				t.Errorf("topic %q lists -%s, which `loopy %s` does not define", topic.key, name, topic.cmd)
			}
			covered[cf{topic.cmd, name}] = true
		}
	}
	for k := range defined {
		if !covered[k] {
			t.Errorf("`loopy %s -%s` appears in no help topic; add it in help.go", k.cmd, k.flag)
		}
	}
}

// TestEveryCommandHasATopic: `loopy CMD -h` prints the topic keyed by the command name.
func TestEveryCommandHasATopic(t *testing.T) {
	for _, c := range commands() {
		if tp := lookupTopic(normalizeTopic(c.name)); tp == nil || tp.cmd != c.name {
			t.Errorf("command %q has no help topic of its own", c.name)
		}
	}
}

func TestHelpTopicKeysAreUnique(t *testing.T) {
	seen := map[string]string{}
	for _, topic := range helpTopics {
		for _, name := range append([]string{topic.key}, topic.aliases...) {
			key := normalizeTopic(name)
			if prev, dup := seen[key]; dup {
				t.Errorf("topic key %q (%s) collides with topic %q", key, name, prev)
			}
			seen[key] = topic.key
		}
	}
}

func TestHelpRendersEveryTopic(t *testing.T) {
	for _, topic := range append([]string{"", "all", "topics"}, keys()...) {
		var b bytes.Buffer
		if !printHelp(&b, topic) {
			t.Errorf("topic %q not found", topic)
		}
		if strings.Contains(b.String(), "(undefined)") {
			t.Errorf("topic %q renders an undefined flag", topic)
		}
	}
}

func keys() []string {
	var out []string
	for _, t := range helpTopics {
		out = append(out, t.key)
	}
	return out
}

func TestDescribeDays(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want string
	}{
		{[]string{"2026-10-08"}, "1 day, 2026-10-08"},
		{[]string{"2026-10-13", "2026-10-14", "2026-10-15", "2026-10-16"}, "4 days, 2026-10-13 to 10-16"},
		{[]string{"2026-10-08", "2026-10-13", "2026-10-16"}, "3 days between 2026-10-08 and 10-16"},
		{nil, "no days"},
	} {
		if got := describeDays(c.in); got != c.want {
			t.Errorf("describeDays(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}
