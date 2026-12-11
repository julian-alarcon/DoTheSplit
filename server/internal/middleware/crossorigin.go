package middleware

import (
	"fmt"
	"net/http"
	"strings"
)

// CrossOrigin rejects cross-origin, state-changing browser requests (CSRF)
// with net/http's CrossOriginProtection. Use it on cookie-authenticated routes
// (the dts_refresh endpoints): bearer-authed routes are CSRF-immune already.
//
//   - Same-origin requests and non-browser clients (no Sec-Fetch-Site or
//     Origin header, e.g. native apps) pass.
//   - trusted lists the extra origins that may call cross-origin, matching
//     the CORS allow-list; entries may be comma-separated.
func CrossOrigin(trusted ...string) (Middleware, error) {
	cop := http.NewCrossOriginProtection()
	for _, group := range trusted {
		for o := range strings.SplitSeq(group, ",") {
			if o = strings.TrimSpace(o); o == "" {
				continue
			}
			if err := cop.AddTrustedOrigin(o); err != nil {
				return nil, fmt.Errorf("cross-origin trusted origin %q: %w", o, err)
			}
		}
	}
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSONError(w, http.StatusForbidden, "cross_origin", "cross-origin request rejected")
	}))
	return cop.Handler, nil
}
