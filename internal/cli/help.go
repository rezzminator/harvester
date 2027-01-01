package cli

import (
	"fmt"
	"io"
	"strings"
)

// Usage is shared by discovery and argument errors. Reading has no verb.
func Usage(topic string) string {
	switch topic {
	case "":
		return `usage: harvester [--refresh] [--include-content=false] [--offset N] [--ocr-language latin|zh|ja|ar|ru|he] [--json] [--header 'Name: value']... [--] <url|path|identifier>...
       harvester help <command>

Read 1–50 sources. --refresh bypasses the cache; --include-content=false prints sizes and paths instead of text. Continue one truncated source with --offset N. Use -- before literal sources.
Commands: ask, download-file, search, mcp, serve, setup, status, replace-daemon, stop, doctor, config, version.`
	case "help":
		return "usage: harvester help [command]\nShow the command list or the usage of one command."
	case "ask":
		return `usage: harvester ask -p <prompt> [--engine claude|codex] [--model MODEL] [--effort EFFORT] [--refresh] <url|path|identifier>...
Ask the configured engine one question over 1–50 sources. --prompt is the long form of -p; --ask is an alias for ask.`
	case "download-file":
		return `usage: harvester download-file [--json] [--header 'Name: value']... <url>...
Save the original bytes of 1–50 URLs without parsing. Prints a receipt for each.`
	case "search":
		return `usage: harvester search [--type any|paper|book] [--limit N] [--json] [--] <query>...
Find papers and books (default: any, 8 results; limit 1–25). Pass a returned handle to harvester as a source.`
	case "mcp":
		return "usage: harvester mcp\nProxy MCP over stdio to the shared daemon, starting it if needed."
	case "serve":
		return "usage: harvester serve\nRun the daemon and any enabled external gateway in the foreground."
	case "setup":
		return "usage: harvester setup [--offline]\nProvision conversion and managed search, then refresh the daemon. --offline uses local caches without downloads."
	case "status":
		return "usage: harvester status [--json]\nReport daemon and gateway status."
	case "replace-daemon":
		return "usage: harvester replace-daemon [--json]\nHand a running daemon over to this build. Start an absent daemon only for an enabled external gateway."
	case "stop":
		return "usage: harvester stop\nDrain and stop the daemon."
	case "doctor":
		return `usage: harvester doctor [--json] [--skip-conversion]
       harvester doctor --contract [--since RFC3339]
Check health, including live search; warnings exit 1. --contract runs read-only local checks and counts log rows since the given time (default: 24 hours ago).`
	case "config":
		return "usage: harvester config path|show\nPrint the config path or effective settings."
	case "config path":
		return "usage: harvester config path\nPrint the config path without loading it."
	case "config show":
		return "usage: harvester config show\nPrint effective settings as JSON and the search backend on stderr."
	case "version":
		return "usage: harvester version\nPrint the binary version (also --version)."
	}
	return ""
}

// OptionIndex follows the CLI's value-taking flags, including Go's one-dash
// spellings. A flag value or literal after -- never selects a command or help.
func OptionIndex(args []string, options ...string) int {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		for _, option := range options {
			if arg == option {
				return i
			}
		}
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "-") {
			switch strings.TrimPrefix(arg[1:], "-") {
			case "p", "prompt", "model", "engine", "effort", "header", "offset", "ocr-language", "type", "limit", "since":
				i++
			}
		}
	}
	return -1
}

// Help handles discovery before config, logs or daemon work. An unrecognized
// first word is normally a source; only help explicitly expects a command.
func Help(args []string, stdout, stderr io.Writer) (int, bool) {
	if len(args) == 0 {
		fmt.Fprintln(stderr, Usage(""))
		return 2, true
	}
	var topic string
	if args[0] == "help" {
		topic = strings.Join(args[1:], " ")
		if topic == "--help" || topic == "-h" {
			topic = "help"
		}
	} else {
		at := OptionIndex(args, "--help", "-h", "-help", "--h")
		if at < 0 {
			return 0, false
		}
		switch {
		case args[0] == "config" && at > 1:
			topic = strings.Join(args[:at], " ")
		case args[0] == "--version":
			topic = "version"
		case args[0] == "download":
			topic = "download"
		case Usage(args[0]) != "":
			topic = args[0]
		case OptionIndex(args, "--ask") >= 0:
			topic = "ask"
		}
	}
	if topic == "download" {
		fmt.Fprintln(stderr, "harvester: unknown command \"download\"; use harvester download-file <url>...")
		return 2, true
	}
	usage := Usage(topic)
	if usage == "" {
		fmt.Fprintf(stderr, "harvester: unknown help topic %q; run harvester --help for commands\n", topic)
		return 2, true
	}
	fmt.Fprintln(stdout, usage)
	return 0, true
}
