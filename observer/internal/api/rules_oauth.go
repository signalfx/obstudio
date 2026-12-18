package api

import (
	"encoding/json"
	"errors"
	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"net/http"
)

func registerRulesOAuth(mux *http.ServeMux, workspace *organizationrules.Workspace) {
	registerRulesOAuthWithSessions(mux, workspace, &organizationrules.RulesOAuthSignIns{})
}

func registerRulesOAuthWithSessions(mux *http.ServeMux, workspace *organizationrules.Workspace, sessions *organizationrules.RulesOAuthSignIns) {
	for _, action := range []string{"discover", "start", "poll", "cancel"} {
		mux.HandleFunc("POST /api/organization/rules/connections/oauth/"+action, localMutation(func(w http.ResponseWriter, r *http.Request) {
			var input struct {
				organizationrules.RulesOAuthInput
				ID string `json:"id,omitempty"`
			}
			r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if decoder.Decode(&input) != nil {
				rulesAPIError(w, 400, errors.New("invalid OAuth connection settings"))
				return
			}
			var result any
			var err error
			switch action {
			case "discover":
				result, err = sessions.Discover(r.Context(), input.RulesOAuthInput)
			case "start":
				var status organizationrules.RulesOAuthStatus
				status, err = sessions.Start(r.Context(), input.RulesOAuthInput, workspace)
				result = status
				if r.Context().Err() != nil && status.ID != "" {
					sessions.Cancel(status.ID)
				}
			case "poll":
				result, err = sessions.Poll(r.Context(), input.ID, workspace)
			case "cancel":
				sessions.Cancel(input.ID)
				result = map[string]string{"status": "canceled"}
			}
			if err != nil {
				rulesAPIError(w, 422, err)
				return
			}
			writeSameOriginJSON(w, result)
		}))
	}
}
