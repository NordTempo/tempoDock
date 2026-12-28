package compose

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// hiddenMark is around the name of a variable whose value is kept out of
// a text (see hideSecrets): a byte no Compose file can hold.
const hiddenMark = "\x00"

var (
	// flagUseRe matches a flag given a variable: --token ${VAR}, --token=$VAR.
	flagUseRe = regexp.MustCompile(`(?:^|[\s"'])--?([A-Za-z][\w-]*)(?:=|\s+)["']?\$\{?([A-Za-z_]\w*)`)
	// urlPasswordRe matches the password of a URL anywhere in a text.
	urlPasswordRe = regexp.MustCompile(`://[^/\s@:]*:([^\s@]+)@`)
	hiddenRe      = regexp.MustCompile(hiddenMark + `(\w+)` + hiddenMark)
)

// hideSecrets interpolates the words of one command, health check or URL
// without writing a secret's value: a variable that holds one, by its
// name, its value, the flag it is given to or its place in a URL, becomes
// a mark that showHidden and shellQuoteHidden render as ${NAME}. secrets
// are the values left out, missing what interpolate reports.
func hideSecrets(words []string, lookup lookupFunc) (out []string, secrets map[string]string, missing []string) {
	raw := strings.Join(words, " ")
	flagged := map[string]bool{}
	for _, m := range flagUseRe.FindAllStringSubmatch(raw, -1) {
		if isSecretKey(strings.ReplaceAll(m[1], "-", "_")) {
			flagged[m[2]] = true
		}
	}
	plain, _ := interpolate(raw, lookup)
	passwords := urlPasswordRe.FindAllStringSubmatch(plain, -1)
	secrets = map[string]string{}
	hide := func(name, value string) (string, bool) {
		inURL := slices.ContainsFunc(passwords, func(m []string) bool { return strings.Contains(m[1], value) })
		if value == "" || !isSecretKey(name) && !isSecretValue(value) && !flagged[name] && !inURL {
			return "", false
		}
		secrets[name] = value
		return hiddenMark + name + hiddenMark, true
	}
	out = make([]string, len(words))
	for i, w := range words {
		var miss []string
		out[i], miss = interpolateHiding(w, lookup, hide)
		missing = append(missing, miss...)
	}
	return out, secrets, missing
}

// showHidden writes hidden variables as ${NAME}, for a message or a shell
// line that is used as it was written.
func showHidden(s string) string { return hiddenRe.ReplaceAllString(s, "$${$1}") }

// shellQuoteHidden is shellQuote for a word with hidden variables, which
// the shell expands.
func shellQuoteHidden(w string) string {
	var b strings.Builder
	for i, part := range strings.Split(w, hiddenMark) {
		switch {
		case i%2 == 1:
			b.WriteString(`"${` + part + `}"`)
		case part != "" || w == "":
			b.WriteString(shellQuote(part))
		}
	}
	return b.String()
}

// shellJoinHidden is shellJoin for words with hidden variables.
func shellJoinHidden(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = shellQuoteHidden(w)
	}
	return strings.Join(quoted, " ")
}

// secretVariables makes the secrets a start command reads variables of
// the service, and says so. A variable the service sets itself wins, as
// it does in the container.
func (c *converter) secretVariables(s *svc, key string, secrets map[string]string) {
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		if msg := validKey(name); msg != "" {
			c.warn(s, key, "%s uses the secret ${%s}, which isn't written into the start command. %s %s", key, name, name, msg)
			continue
		}
		if v, ok := s.vars[name]; ok && v.value != secrets[name] {
			c.warn(s, key, "%s uses the secret ${%s} from .env, and the service sets another value for %s, which the start command reads instead.", key, name, name)
		} else if !ok {
			s.vars[name] = &variable{value: secrets[name], raw: "${" + name + "}"}
		}
		s.vars[name].secret = true
		c.warn(s, key, "%s uses the secret ${%s}, so its value isn't written into the start command: the command runs in a shell and reads it from the service's secret variable %s. If the image has no shell, or its entrypoint doesn't run its arguments as a command, set the variable the image itself reads for it and take it out of the start command.", key, name, name)
	}
}
