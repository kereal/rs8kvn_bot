// Package sanitize holds the text redaction rules shared by the node health
// check in the admin panel and the live node card in the service layer.
package sanitize

import (
	"regexp"
	"strings"
)

// userInfoRe matches credentials embedded in a URL: «http://user:pass@host» →
// «http://***@host». Error strings from HTTP clients carry the full URL, so
// the userinfo must never reach an API response.
var userInfoRe = regexp.MustCompile(`://[^/@\s]+@`)

// NodeError removes a panel API token and URL userinfo from a free-form error
// message. Both callers (admin health check and service live card) used to
// keep private copies of these rules; one implementation prevents divergence.
func NodeError(message, token string) string {
	if token = strings.TrimSpace(token); token != "" {
		message = strings.ReplaceAll(message, token, "***")
	}

	return userInfoRe.ReplaceAllString(message, "://***@")
}
