package gateway

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/ar4mirez/lucy/internal/policy"
)

// The model route (LUCY-CRED-001): a Pilot in its org's container holds no model login, so its
// harness calls the model through the org's route of this name, over the run's gateway socket,
// and the gateway adds the org's model credential like any other route's.

// ModelRoute is the name of the route a Pilot's model calls go through.
const ModelRoute = "models"

// modelCalls are the POSTs that only ask the model: a message, and the count of one's tokens.
var modelCalls = []string{"/" + ModelRoute + "/v1/messages", "/" + ModelRoute + "/v1/messages/count_tokens"}

// modelCall reports whether u asks the model and changes nothing: the one write a read-only (a
// research run's) capability may make, since its Pilot cannot think without it. u.Path is the
// recorded form of the worker's path, so it is compared with the recorded form of each call.
func modelCall(route string, u Use) bool {
	return route == ModelRoute && u.Method == http.MethodPost && slices.ContainsFunc(modelCalls, func(p string) bool {
		return u.Path == policy.RecordedResource(policy.KindFetch, p)
	})
}

// A subscription's OAuth token, as `claude setup-token` makes one, is accepted by Anthropic's API
// only in Authorization with this beta named. The harness holds no token, so it does not name it.
const (
	oauthTokenPrefix = "sk-ant-oat" // #nosec G101 -- the public prefix such tokens share, not a token
	oauthBeta        = "oauth-2025-04-20"
	betaHeader       = "Anthropic-Beta"
)

// nameOAuthBeta adds the OAuth beta to out's betas when the credential it now carries in
// Authorization is such a token.
func nameOAuthBeta(out *http.Request, header string, secret []byte) {
	if header != "Authorization" || !bytes.HasPrefix(secret, []byte(oauthTokenPrefix)) {
		return
	}
	betas := strings.Join(out.Header.Values(betaHeader), ",")
	switch {
	case betas == "":
		betas = oauthBeta
	case !strings.Contains(betas, oauthBeta):
		betas += "," + oauthBeta
	}
	out.Header.Set(betaHeader, betas)
}

// streamed reports whether an answer is a stream of server-sent events, as a model's is.
func streamed(h http.Header) bool {
	t, _, err := mime.ParseMediaType(h.Get("Content-Type"))
	return err == nil && t == "text/event-stream"
}

// flusher writes to a worker and flushes each write, so a streamed answer reaches it as it comes
// rather than when a buffer fills. Flushing is best effort: a worker that has gone fails the next
// write.
type flusher struct {
	w io.Writer
	c *http.ResponseController
}

func (f flusher) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	_ = f.c.Flush()
	return n, err
}
