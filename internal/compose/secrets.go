package compose

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// hiddenMark is around the name and the value of a hidden variable (see
// hideSecrets): a byte neither a Compose file nor a variable can hold.
const hiddenMark = "\x00"

var (
	// flagUseRe matches a flag given a variable: --token ${VAR}, --token=$VAR.
	flagUseRe = regexp.MustCompile(`(?:^|[\s"'])--?([A-Za-z][\w-]*)(?:=|\s+)["']?\$\{?([A-Za-z_]\w*)`)
	// urlPasswordRe matches the password of a URL anywhere in a text, up to
	// the last @: one that isn't escaped can hold any character.
	urlPasswordRe = regexp.MustCompile(`://[^/\s@:]*:(\S+)@`)
	hiddenRe      = regexp.MustCompile(hiddenMark + `(\w+)` + hiddenMark + `[^` + hiddenMark + `]*` + hiddenMark)
)

// hideSecrets interpolates the words of one command, health check or URL
// and marks what is secret: a variable that is one by its name, its value,
// the flag it is given to or its place in a URL. The marks still hold the
// value, so render every word with showHidden or secretLine. missing is
// what interpolate reports.
func hideSecrets(words []string, lookup lookupFunc) (out []string, secret bool, missing []string) {
	raw := strings.Join(words, " ")
	flagged := map[string]bool{}
	for _, m := range flagUseRe.FindAllStringSubmatch(raw, -1) {
		if isSecretKey(strings.ReplaceAll(m[1], "-", "_")) {
			flagged[m[2]] = true
		}
	}
	plain, _ := interpolate(raw, lookup)
	passwords := urlPasswordRe.FindAllStringSubmatch(plain, -1)
	hide := func(name, value string) (string, bool) {
		value = strings.ReplaceAll(value, hiddenMark, "")
		inURL := slices.ContainsFunc(passwords, func(m []string) bool { return strings.Contains(m[1], value) })
		if value == "" || !isSecretKey(name) && !isSecretValue(value) && !flagged[name] && !inURL {
			return "", false
		}
		secret = true
		return hiddenMark + name + hiddenMark + value + hiddenMark, true
	}
	out = make([]string, len(words))
	for i, w := range words {
		var miss []string
		out[i], miss = interpolateHiding(w, lookup, hide)
		missing = append(missing, miss...)
	}
	return out, secret, missing
}

// showHidden writes a whole text's hidden variables as ${NAME}, for a
// message.
func showHidden(s string) string { return hiddenRe.ReplaceAllString(s, "$${$1}") }

// secretLine joins words into a command line sh splits back into them,
// with each hidden value read from a secret variable of the service, and
// says so. A value that was split over several words is a variable each.
func (c *converter) secretLine(s *svc, key string, words []string) string {
	const plain, name, value = 0, 1, 2
	state, hidden := plain, ""
	lines := make([]string, len(words))
	for i, w := range words {
		for j, part := range strings.Split(w, hiddenMark) {
			if j > 0 {
				state = (state + 1) % 3
			}
			switch {
			case state == name:
				hidden = part
			case part == "":
			case state == value:
				lines[i] += `"${` + c.secretVariable(s, key, hidden, part) + `}"`
			default:
				lines[i] += shellQuote(part)
			}
		}
		if lines[i] == "" {
			lines[i] = shellQuote("")
		}
	}
	return strings.Join(lines, " ")
}

// secretVariable is the service's secret variable that holds value: name,
// or name with a number when the service has another value for it.
func (c *converter) secretVariable(s *svc, key, name, value string) string {
	if msg := validKey(name); msg != "" {
		c.warn(s, key, "%s uses the secret ${%s}, which isn't written into the start command. %s %s", key, name, name, msg)
		return name
	}
	free := name
	for n := 2; s.vars[free] != nil && s.vars[free].value != value; n++ {
		free = fmt.Sprintf("%s_%d", name, n)
	}
	if s.vars[free] == nil {
		s.vars[free] = &variable{value: value, raw: "${" + name + "}"}
	}
	s.vars[free].secret = true
	c.warn(s, key, "%s uses the secret ${%s}, so its value isn't written into the start command: the command runs in a shell and reads it from the service's secret variable %s. If the image has no shell, or its entrypoint doesn't run its arguments as a command, set the variable the image itself reads for it and take it out of the start command.", key, name, free)
	return free
}
