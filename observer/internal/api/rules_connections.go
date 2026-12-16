package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func registerRulesConnections(mux *http.ServeMux, workspace *organizationrules.Workspace) {
	registerRulesOAuth(mux, workspace)
	mux.HandleFunc("GET /api/organization/rules/connections/status", func(w http.ResponseWriter, r *http.Request) {
		status, err := workspace.SavedConnectionStatus(r.URL.Query().Get("id"))
		if err != nil {
			rulesAPIError(w, 422, err)
			return
		}
		writeSameOriginJSON(w, status)
	})
	mux.HandleFunc("GET /api/organization/rules/connections", func(w http.ResponseWriter, r *http.Request) {
		store, err := workspace.Connections()
		if err != nil {
			rulesAPIError(w, 500, err)
			return
		}
		connections, err := store.List()
		if err != nil {
			rulesAPIError(w, 500, err)
			return
		}
		writeSameOriginJSON(w, map[string]any{"connections": connections})
	})
	for _, action := range []string{"save", "test", "remove", "disconnect"} {
		mux.HandleFunc("POST /api/organization/rules/connections/"+action, localMutation(func(w http.ResponseWriter, r *http.Request) {
			var input struct {
				organizationrules.ConnectionInput
				URL string `json:"url"`
				// Detect the field without populating the connection's credential lookup.
				RequestedTokenEnv json.RawMessage `json:"tokenEnv"`
			}
			r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&input); err != nil {
				rulesAPIError(w, 400, errors.New("invalid repository connection settings"))
				return
			}
			if action == "save" && input.RequestedTokenEnv != nil {
				rulesAPIError(w, http.StatusBadRequest, errors.New("use the Studio CLI to configure an environment-backed connection"))
				return
			}
			store, err := workspace.Connections()
			if err != nil {
				rulesAPIError(w, 500, err)
				return
			}
			switch action {
			case "disconnect":
				if err := workspace.DisconnectStoredConnection(r.Context(), input.ID); err != nil {
					rulesAPIError(w, 422, err)
					return
				}
				status, err := workspace.SavedConnectionStatus(input.ID)
				if err != nil {
					rulesAPIError(w, 422, err)
					return
				}
				writeSameOriginJSON(w, status)
			case "save":
				connection, err := store.Save(r.Context(), input.ConnectionInput, input.URL)
				if err != nil {
					rulesAPIError(w, 422, err)
					return
				}
				writeSameOriginJSON(w, connection)
			case "test":
				if input.URL == "" {
					if cfg, err := workspace.SourceConfig(); err == nil {
						input.URL = cfg.URL
					}
				}
				result, err := workspace.TestStoredConnection(r.Context(), input.ID, input.URL)
				if err != nil {
					rulesAPIError(w, 422, err)
					return
				}
				writeSameOriginJSON(w, result)
			case "remove":
				cfg, err := workspace.SourceConfig()
				if err != nil {
					rulesAPIError(w, http.StatusUnprocessableEntity, err)
					return
				}
				if cfg.Connection == input.ID {
					rulesAPIError(w, 409, errors.New("select another rules connection before removing this one"))
					return
				}
				if err := workspace.RemoveStoredConnection(input.ID); err != nil {
					rulesAPIError(w, 422, err)
					return
				}
				writeSameOriginJSON(w, map[string]string{"status": "removed"})
			}
		}))
	}
}
