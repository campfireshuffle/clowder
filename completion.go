package main

import (
	"flag"
	"fmt"
	"sort"
	"strings"
)

// The completion scripts pass the words after "clowder", up to and including
// the one being completed, to clowder __complete, which prints one candidate
// per line. The shell filters them by what's typed.
var completionScripts = map[string]string{
	"bash": `_clowder() {
	local IFS=$'\n'
	COMPREPLY=($(compgen -W "$(clowder __complete "${COMP_WORDS[@]:1:COMP_CWORD}")" -- "${COMP_WORDS[COMP_CWORD]}"))
}
complete -o default -F _clowder clowder
`,
	"zsh": `#compdef clowder
_clowder() {
	local -a c
	c=(${(f)"$(clowder __complete "${(@)words[2,CURRENT]}")"})
	compadd -a c
}
compdef _clowder clowder
`,
	"fish": `function __clowder_complete
	set -l words (commandline -opc)
	clowder __complete $words[2..-1] "$(commandline -ct)"
end
complete -c clowder -f -a '(__clowder_complete)'
`,
}

func completion(shell string) error {
	script, ok := completionScripts[shell]
	if !ok {
		return fmt.Errorf("there's no completion for %q; use bash, zsh or fish", shell)
	}
	fmt.Fprint(out, script)
	return nil
}

// complete returns the candidates for the last of words, the arguments typed
// after "clowder". It reads state.json and never starts the daemon.
func complete(words []string) []string {
	if len(words) <= 1 {
		return commandNames()
	}
	name, cur := words[0], words[len(words)-1]
	c := lookup(name)
	if name == "help" {
		if len(words) == 2 {
			return commandNames()
		}
		return nil
	}
	if c == nil {
		return nil
	}
	if strings.HasPrefix(cur, "-") {
		fs := flag.NewFlagSet(name, flag.ContinueOnError)
		c.setup(fs)
		flags := []string{"--help"}
		fs.VisitAll(func(f *flag.Flag) { flags = append(flags, "--"+f.Name) })
		return flags
	}
	pos := 0
	for _, w := range words[1 : len(words)-1] {
		if !strings.HasPrefix(w, "-") {
			pos++
		}
	}
	if pos > 0 {
		return nil
	}
	switch name {
	case "completion":
		return []string{"bash", "fish", "zsh"}
	case "relay":
		return []string{"default"}
	}
	st, err := loadState()
	if err != nil {
		return nil
	}
	var got []string
	switch name {
	case "connect", "nc":
		for _, id := range st.peers() {
			m := st.Members[id]
			for share := range m.Shares {
				if name == "connect" || !m.UDP[share] {
					got = append(got, m.Name+"/"+share)
				}
			}
		}
	case "disconnect":
		for _, c := range st.Connects {
			got = append(got, st.connName(c))
		}
	case "unshare":
		got = sortedKeys(st.Shares)
	case "remove":
		for _, id := range st.peers() {
			got = append(got, st.Members[id].Name)
		}
	}
	sort.Strings(got)
	return got
}

func commandNames() []string {
	names := []string{"help"}
	for _, c := range commands {
		names = append(names, c.name)
	}
	sort.Strings(names)
	return names
}
