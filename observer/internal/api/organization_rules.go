package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/skillpackage"
)

func registerOrganizationRules(mux *http.ServeMux, workspace *organizationrules.Workspace, activity ...RulesActivity) {
	registerRulesConversionJobs(mux, activity...)
	registerRulesConnections(mux, workspace)
	registerConfluenceConnections(mux, workspace)
	mux.HandleFunc("POST /api/organization/rules/models", localMutation(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Agent string `json:"agent"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil {
			rulesAPIError(w, 400, errors.New("select a coding agent"))
			return
		}
		catalog, err := organizationrules.ListConversionModels(r.Context(), input.Agent)
		if err != nil {
			rulesAPIError(w, 422, err)
			return
		}
		writeSameOriginJSON(w, catalog)
	}))
	mux.HandleFunc("GET /api/organization/rules/status", func(w http.ResponseWriter, r *http.Request) {
		writeSameOriginJSON(w, workspace.SetupStatus("http://"+r.Host))
	})
	mux.HandleFunc("POST /api/organization/rules/resolve", localMutation(func(w http.ResponseWriter, r *http.Request) {
		var input organizationrules.LoadRequest
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			rulesAPIError(w, 400, err)
			return
		}
		doc, err := workspace.Load(r.Context(), input, "http://"+r.Host)
		if err != nil {
			doc.SourceError = err.Error()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusUnprocessableEntity)
		}
		writeSameOriginJSON(w, doc)
	}))
	mux.HandleFunc("GET /api/organization/rules/conversion", func(w http.ResponseWriter, r *http.Request) { writeSameOriginJSON(w, workspace.Conversion()) })
	mux.HandleFunc("POST /api/organization/rules/convert", localMutation(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Agent  string                           `json:"agent"`
			Model  string                           `json:"model,omitempty"`
			Effort string                           `json:"effort,omitempty"`
			URL    string                           `json:"url"`
			Source organizationrules.SourceDocument `json:"source"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, organizationrules.MaxDocumentBytes*2)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			rulesAPIError(w, 400, err)
			return
		}
		ctx, err := organizationrules.WithConversionModel(r.Context(), input.Model)
		if err != nil {
			rulesAPIError(w, 422, err)
			return
		}
		ctx, err = organizationrules.WithConversionEffort(ctx, input.Effort)
		if err != nil {
			rulesAPIError(w, 422, err)
			return
		}
		if input.URL != "" {
			source, err := organizationrules.CommandDocumentReader(os.Getenv("OBSTUDIO_DOCUMENT_READER"))(ctx, input.URL)
			if err != nil {
				rulesAPIError(w, 422, err)
				return
			}
			input.Source = source
		}
		result, err := organizationrules.Convert(ctx, input.Agent, input.Source, nil)
		if err != nil {
			rulesAPIError(w, 422, err)
			return
		}
		if r.Context().Err() != nil {
			return
		}
		workspace.SetConversionContext(r.Context(), result)
		writeSameOriginJSON(w, result)
	}))
	mux.HandleFunc("GET /api/organization/rules", func(w http.ResponseWriter, r *http.Request) {
		doc, err := workspace.ReadStatus()
		if err != nil {
			doc = organizationrules.Document{SourceError: err.Error(), Diagnostics: []organizationrules.Diagnostic{}}
		}
		status := workspace.SetupStatus("http://" + r.Host)
		doc.Setup = &status
		writeSameOriginJSON(w, doc)
	})
	mux.HandleFunc("POST /api/organization/rules/source", localMutation(func(w http.ResponseWriter, r *http.Request) {
		var cfg organizationrules.SourceConfig
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			rulesAPIError(w, 400, err)
			return
		}
		doc, err := workspace.SelectSource(r.Context(), cfg, "http://"+r.Host)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, organizationrules.ErrSourceChanged) {
				status = http.StatusConflict
			}
			rulesAPIError(w, status, err)
			return
		}
		if cfg.Mode == "remote" {
			local, _ := workspace.Read()
			doc.LocalHash = &local.Hash
		}
		writeSameOriginJSON(w, doc)
	}))
	mux.HandleFunc("GET /api/organization/rules/schema", func(w http.ResponseWriter, r *http.Request) { writeSameOriginJSON(w, organizationrules.Schema()) })
	for _, action := range []string{"validate", "save"} {
		mux.HandleFunc("POST /api/organization/rules/"+action, localMutation(func(w http.ResponseWriter, r *http.Request) {
			var input struct {
				YAML         string  `json:"yaml"`
				ExpectedHash *string `json:"expectedHash"`
				SelectLocal  bool    `json:"selectLocal,omitempty"`
			}
			r.Body = http.MaxBytesReader(w, r.Body, organizationrules.MaxBytes*2)
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&input); err != nil {
				rulesAPIError(w, http.StatusBadRequest, err)
				return
			}
			data := []byte(input.YAML)
			doc := organizationrules.Inspect(data)
			if action == "save" {
				if len(doc.Diagnostics) > 0 {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Cache-Control", "no-store")
					w.WriteHeader(http.StatusUnprocessableEntity)
					writeSameOriginJSON(w, doc)
					return
				}
				if input.ExpectedHash == nil {
					rulesAPIError(w, http.StatusBadRequest, errors.New("expectedHash is required"))
					return
				}
				directory, err := workspace.Directory()
				if err != nil {
					rulesAPIError(w, http.StatusInternalServerError, err)
					return
				}
				if input.SelectLocal {
					_, doc.Path, err = skillpackage.ImportLocalIfHash(directory, data, *input.ExpectedHash)
				} else {
					_, doc.Path, err = skillpackage.ImportIfHash(directory, data, *input.ExpectedHash)
				}
				if err != nil {
					status := http.StatusInternalServerError
					if errors.Is(err, skillpackage.ErrRulesChanged) {
						status = http.StatusConflict
					}
					rulesAPIError(w, status, err)
					return
				}
				doc.LocalHash = &doc.Hash
				if input.SelectLocal {
					doc.SourceConfig = &organizationrules.SourceConfig{Mode: "local"}
					setup := workspace.SetupStatus("http://" + r.Host)
					doc.Setup = &setup
				}
			}
			writeSameOriginJSON(w, doc)
		}))
	}
}

func rulesAPIError(w http.ResponseWriter, status int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}
