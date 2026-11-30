package main

import (
	"fmt"
	"os"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		printHelp(os.Stdout, "")
		return 0
	}
	switch args[0] {
	case "-h", "--help", "help":
		printHelp(os.Stdout, "")
		return 0
	case "--version", "-V", "version":
		fmt.Printf("bdx %s\n", bdxVersion)
		return 0
	case "install":
		return cmdInstall(args[1:])
	case "schema":
		return cmdSchema(args[1:])
	case "describe":
		return cmdDescribe(args[1:])
	case "properties":
		return cmdProperties(args[1:])
	case "set":
		return cmdSet(args[1:])
	case "unset":
		return cmdUnset(args[1:])
	case "append":
		return cmdAppend(args[1:])
	case "remove":
		return cmdRemove(args[1:])
	case "get":
		return cmdGet(args[1:])
	case "query":
		return cmdQuery(args[1:])
	case "validate":
		return cmdValidate(args[1:])
	}
	return die(2, "unknown command %q; run 'bdx --help'", args[0])
}

type argSpec struct {
	boolFlags          []string
	valueFlags         []string
	allowUnknownValues bool
}

type parsedArgs struct {
	pos   []string
	vals  map[string]string
	bools map[string]bool
	extra map[string]string
}

// parseArgs is a small flag parser. Known flags are typed; with
// allowUnknownValues every unknown --flag is accepted as a value flag (used by
// append, whose item flags come from the stored schema).
func parseArgs(args []string, spec argSpec) (*parsedArgs, error) {
	p := &parsedArgs{vals: map[string]string{}, bools: map[string]bool{}, extra: map[string]string{}}
	isBool := map[string]bool{"help": true}
	for _, b := range spec.boolFlags {
		isBool[b] = true
	}
	isValue := map[string]bool{}
	for _, v := range spec.valueFlags {
		isValue[v] = true
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			p.pos = append(p.pos, args[i+1:]...)
			return p, nil
		case a == "-h":
			p.bools["help"] = true
		case a == "-" || !strings.HasPrefix(a, "-"):
			p.pos = append(p.pos, a)
		case !strings.HasPrefix(a, "--"):
			return nil, fmt.Errorf("unknown flag %q", a)
		default:
			name := a[2:]
			val := ""
			hasVal := false
			if j := strings.IndexByte(name, '='); j >= 0 {
				val = name[j+1:]
				name = name[:j]
				hasVal = true
			}
			if name == "" {
				return nil, fmt.Errorf("invalid flag %q", a)
			}
			if isBool[name] {
				if hasVal {
					return nil, fmt.Errorf("flag --%s does not take a value", name)
				}
				p.bools[name] = true
				continue
			}
			if isValue[name] || spec.allowUnknownValues {
				if !hasVal {
					if i+1 >= len(args) {
						return nil, fmt.Errorf("flag --%s needs a value", name)
					}
					i++
					val = args[i]
				}
				target := p.vals
				if !isValue[name] {
					target = p.extra
				}
				if _, dup := target[name]; dup {
					return nil, fmt.Errorf("flag --%s given more than once", name)
				}
				target[name] = val
				continue
			}
			return nil, fmt.Errorf("unknown flag --%s", name)
		}
	}
	return p, nil
}
