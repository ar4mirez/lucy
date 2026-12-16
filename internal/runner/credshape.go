package runner

import "regexp"

// The shapes of credentials that are recognised by their form alone. Each is looked for anywhere
// in a text, and a key's prefix must not be the middle of a longer word.
var credentialShapes = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----`),
	regexp.MustCompile(`(^|[^A-Za-z0-9])(` +
		`sk-ant-[A-Za-z0-9_-]{8,}` + // Anthropic
		`|sk-((proj|svcacct|admin)-[A-Za-z0-9_-]{16,}|[A-Za-z0-9]{20,})` + // OpenAI
		`|sk-or-[A-Za-z0-9_-]{16,}` + // OpenRouter
		`|gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{20,}` + // GitHub
		`|(AKIA|ASIA)[0-9A-Z]{16}` + // AWS access key id
		`|AIza[0-9A-Za-z_-]{35}|ya29\.[0-9A-Za-z_-]{20,}` + // Google
		`|xox[abposr]-[0-9A-Za-z-]{10,}` + // Slack
		`|(sk|rk)_(live|test)_[0-9A-Za-z]{16,}` + // Stripe
		`|glpat-[0-9A-Za-z_-]{20,}` + // GitLab
		`|npm_[0-9A-Za-z]{30,}|hf_[0-9A-Za-z]{30,}` + // npm, Hugging Face
		`|lcap_[A-Za-z0-9_-]{43}` + // a lucy run capability
		`|AGE-SECRET-KE[Y]-1[0-9A-Z]{40,}` + // age identity
		`|eyJ[0-9A-Za-z_-]{8,}\.eyJ[0-9A-Za-z_-]{4,}\.[0-9A-Za-z_-]{8,}` + // JSON web token
		`)`),
	// a URL with a password
	regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/\s@'"?#:]*:[^/\s@'"?#]+@`),
}

// holdsCredential reports whether text holds what has the shape of a token, a private key or a
// URL's password. It judges by shape only, never by how random a word looks, so names, paths and
// prose pass; it is not a promise that text holds no secret.
func holdsCredential(text string) bool {
	for _, shape := range credentialShapes {
		if shape.MatchString(text) {
			return true
		}
	}
	return false
}
