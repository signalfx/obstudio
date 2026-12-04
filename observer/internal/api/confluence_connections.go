package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func registerConfluenceConnections(mux *http.ServeMux, workspace *organizationrules.Workspace) {
	signins := &organizationrules.ConfluenceSignIns{}
	mux.HandleFunc("GET /api/organization/rules/documents/connections", func(w http.ResponseWriter, r *http.Request) {
		store, err := workspace.Documents()
		if err != nil {
			rulesAPIError(w, 500, err)
			return
		}
		connections, err := store.List()
		if err != nil {
			rulesAPIError(w, 500, err)
			return
		}
		writeSameOriginJSON(w, map[string]any{"connections": connections, "cloudConfigured": organizationrules.ConfluenceOAuthService() != ""})
	})
	for _, action := range []string{"load", "connect", "signin", "poll", "cancel"} {
		mux.HandleFunc("POST /api/organization/rules/documents/"+action, localMutation(func(w http.ResponseWriter, r *http.Request) {
			var input struct {
				URL            string `json:"url"`
				Connection     string `json:"connection,omitempty"`
				Token          string `json:"token,omitempty"`
				ID             string `json:"id,omitempty"`
				Email          string `json:"email,omitempty"`
				CredentialType string `json:"credentialType,omitempty"`
			}
			r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if decoder.Decode(&input) != nil {
				rulesAPIError(w, 400, errors.New("invalid Confluence connection settings"))
				return
			}
			store, err := workspace.Documents()
			if err != nil {
				rulesAPIError(w, 500, err)
				return
			}
			var result any
			switch action {
			case "load":
				result, err = store.Read(r.Context(), input.URL, input.Connection)
			case "connect":
				var c organizationrules.DocumentConnection
				var source organizationrules.SourceDocument
				switch input.CredentialType {
				case "":
					c, source, err = store.ConnectPAT(r.Context(), input.URL, input.Token, input.Connection)
				case "api-token":
					c, source, err = store.ConnectAPIToken(r.Context(), input.URL, input.Email, input.Token, input.Connection)
				default:
					err = errors.New("choose a supported Confluence sign-in method")
				}
				result = map[string]any{"connection": c, "source": source}
			case "signin":
				result, err = signins.StartReconnect(r.Context(), input.URL, input.Connection, store)
			case "poll":
				result, err = signins.Poll(r.Context(), input.ID, store)
			case "cancel":
				signins.Cancel(input.ID)
				result = map[string]string{"status": "cancelled"}
			}
			if err != nil {
				rulesAPIError(w, 422, err)
				return
			}
			writeSameOriginJSON(w, result)
		}))
	}
}
