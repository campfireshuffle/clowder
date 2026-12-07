package main

import (
	"flag"
	"slices"
	"strings"
	"testing"
)

func TestEveryCommandHasHelp(t *testing.T) {
	for _, c := range commands {
		for _, args := range [][]string{{c.name, "-h"}, {c.name, "-help"}, {c.name, "--help"}, {"help", c.name}} {
			msg, err := capture(t, func() error { return run(args) })
			if err != nil || !strings.HasPrefix(msg, "Usage: clowder "+c.name+" ") {
				t.Errorf("clowder %s: %v\n%s", strings.Join(args, " "), err, msg)
			}
		}
	}
	if _, err := capture(t, func() error { return run([]string{"share", "--tcp", "a", "b"}) }); err == nil {
		t.Error("share took an unknown flag")
	}
	if _, err := capture(t, func() error { return run([]string{"share", "web"}) }); err == nil || !strings.Contains(err.Error(), "usage: clowder share") {
		t.Errorf("a missing argument said %v", err)
	}
}

func TestParseArgsTakesFlagsAnywhere(t *testing.T) {
	for _, args := range [][]string{{"--udp", "game", "1"}, {"game", "--udp", "1"}, {"game", "1", "--udp"}} {
		fs := newTestFlags()
		udp := fs.Bool("udp", false, "")
		rest, err := parseArgs(fs, args)
		if err != nil || !*udp || !slices.Equal(rest, []string{"game", "1"}) {
			t.Errorf("%v: udp=%v rest=%v err=%v", args, *udp, rest, err)
		}
	}
	fs := newTestFlags()
	udp := fs.Bool("udp", false, "")
	if rest, _ := parseArgs(fs, []string{"--", "--udp"}); *udp || !slices.Equal(rest, []string{"--udp"}) {
		t.Errorf("an argument after -- was a flag: %v", rest)
	}
}

func TestComplete(t *testing.T) {
	groupWithB(t)
	saveShare("web", "8080", "tcp")
	saveConnect("b", "web", 0)
	for words, want := range map[string][]string{
		"":                          {"completion", "connect", "disconnect", "down", "help", "invite", "join", "ls", "nc", "relay", "remove", "reset", "share", "unshare", "up", "version"},
		"help ":                     commandNames(),
		"connect ":                  {"b/web"},
		"nc ":                       {"b/web"},
		"connect b/web ":            nil,
		"disconnect ":               {"b/web"},
		"unshare ":                  {"web"},
		"remove ":                   {"b"},
		"remove --":                 {"--help", "--owner-key-stdin"},
		"share --":                  {"--help", "--udp"},
		"relay ":                    {"default"},
		"completion ":               {"bash", "fish", "zsh"},
		"remove --owner-key-stdin ": {"b"},
	} {
		if got := complete(strings.Split(words, " ")); !slices.Equal(got, want) {
			t.Errorf("complete(%q) = %v, want %v", words, got, want)
		}
	}
	for _, shell := range []string{"bash", "zsh", "fish"} {
		if msg, err := capture(t, func() error { return completion(shell) }); err != nil || !strings.Contains(msg, "clowder __complete") {
			t.Errorf("completion %s: %v", shell, err)
		}
	}
}

func newTestFlags() *flag.FlagSet { return flag.NewFlagSet("test", flag.ContinueOnError) }
