package codebox

import "sort"

// hostGitIdentity reads the git identity (P11, written by setup) from the
// host user settings.
func hostGitIdentity() (name, email string) {
	path, err := UserSettingsPath()
	if err != nil {
		return "", ""
	}
	us, err := ReadUserSettings(DefaultFS, path)
	if err != nil {
		return "", ""
	}
	return us.GitName, us.GitEmail
}

// guestGitIdentity resolves the git identity for guest commits: the
// configured values, or the documented defaults when unset.
func guestGitIdentity(gitName, gitEmail string) (name, email string) {
	name, email = "Codebox Agent", "codebox@noreply.localhost"
	if gitName != "" {
		name = gitName
	}
	if gitEmail != "" {
		email = gitEmail
	}
	return name, email
}

// providerKeyAssignments renders the resolved provider keys as env
// assignments, sorted for a stable environment.
func providerKeyAssignments(keys map[string]string) []string {
	names := make([]string, 0, len(keys))
	for name := range keys {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, name+"="+keys[name])
	}
	return out
}
