package organizationrules

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type ciReadRoot struct {
	root *os.Root
	file string
}
type ciSkillTools struct {
	endpoint string
	roots    map[string]ciReadRoot
}

func (tools *ciSkillTools) inputNames() string {
	return strings.Join(slices.Sorted(maps.Keys(tools.roots)), ", ")
}

var errCISourceExcluded = errors.New("generated reports and Git metadata are outside the source scope")

// Each invocation exposes only approved read/search roots, independently of
// the coding agent's user plugins, filesystem tools, and shell configuration.
func startCISkillTools(request CISkillRequest) (*ciSkillTools, func(), error) {
	tools := &ciSkillTools{roots: map[string]ciReadRoot{}}
	closeRoots := func() {
		for _, root := range tools.roots {
			root.root.Close()
		}
	}
	paths := []string{request.Project, request.Rules}
	if request.SourceRulesHash == "" {
		paths = append(paths, request.SkillPath)
	}
	for _, name := range paths {
		if name == "" || !filepath.IsAbs(name) {
			return nil, func() {}, errors.New("CI project, skill, and rules inputs require absolute paths")
		}
	}
	inputs := map[string]string{"project": request.Project, "rules": request.Rules}
	if request.SourceRulesHash == "" {
		inputs["skills"] = filepath.Dir(filepath.Dir(request.SkillPath))
		inputs["testInputs"] = request.TestInputs
		inputs["configuration"] = request.Configuration
	}
	if request.Skill == "otel-verify" {
		inputs["audit"] = request.Audit
		inputs["runtime"] = request.Runtime
	}
	for name, filename := range inputs {
		if filename == "" {
			continue
		}
		directory, file := filename, ""
		if name != "project" && name != "skills" {
			directory, file = filepath.Dir(filename), filepath.Base(filename)
		}
		root, err := os.OpenRoot(directory)
		if err != nil {
			closeRoots()
			return nil, func() {}, fmt.Errorf("open CI read input %s: %w", name, err)
		}
		tools.roots[name] = ciReadRoot{root, file}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		closeRoots()
		return nil, func() {}, err
	}
	endpoint := "/" + rand.Text() + "/mcp"
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+endpoint, tools.handle)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 15 * time.Second}
	go server.Serve(listener)
	tools.endpoint = "http://" + listener.Addr().String() + endpoint
	return tools, func() { server.Close(); closeRoots() }, nil
}

func (tools *ciSkillTools) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "" {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	var request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&request); err != nil {
		http.Error(w, "invalid MCP request", 400)
		return
	}
	if len(request.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var result any
	switch request.Method {
	case "initialize":
		var params struct {
			Version string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(request.Params, &params)
		if !slices.Contains([]string{"2024-11-05", "2025-03-26", "2025-06-18"}, params.Version) {
			params.Version = "2025-06-18"
		}
		result = map[string]any{"protocolVersion": params.Version, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "obstudio-ci-read", "version": "1"}}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		inputs := " Inputs: " + tools.inputNames() + "."
		result = map[string]any{"tools": []any{
			map[string]any{"name": "read", "description": "Read a file with line numbers or list a directory. Append a relative path to a directory input to read a file inside it. Use offset for more results. File reads default to the first 200 lines. Long lines can be truncated." + inputs, "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"path": map[string]string{"type": "string"}, "offset": map[string]string{"type": "integer"}, "limit": map[string]string{"type": "integer"}}, "required": []string{"path"}, "additionalProperties": false}, "annotations": map[string]bool{"readOnlyHint": true, "destructiveHint": false, "openWorldHint": false}},
			map[string]any{"name": "search", "description": "Find a literal string in approved text files. Use a narrow path and an offset for more results. Returns exact lines and reports incomplete searches." + inputs, "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"path": map[string]string{"type": "string"}, "query": map[string]string{"type": "string"}, "offset": map[string]string{"type": "integer"}}, "required": []string{"path", "query"}, "additionalProperties": false}, "annotations": map[string]bool{"readOnlyHint": true, "destructiveHint": false, "openWorldHint": false}},
		}}
	case "tools/call":
		var call struct {
			Name      string `json:"name"`
			Arguments struct {
				Path   string `json:"path"`
				Query  string `json:"query"`
				Offset int    `json:"offset"`
				Limit  int    `json:"limit"`
			} `json:"arguments"`
		}
		err := json.Unmarshal(request.Params, &call)
		var value any
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		if err == nil {
			if call.Name == "read" {
				value, err = tools.read(call.Arguments.Path, call.Arguments.Offset, call.Arguments.Limit)
			} else if call.Name == "search" {
				value, err = tools.search(ctx, call.Arguments.Path, call.Arguments.Query, call.Arguments.Offset)
			} else {
				err = errors.New("only read and search are available")
			}
		}
		message := ""
		if err != nil {
			message = "CI input could not be read: " + err.Error()
		} else {
			data, _ := json.Marshal(value)
			message = string(data)
		}
		result = map[string]any{"isError": err != nil, "content": []any{map[string]string{"type": "text", "text": message}}}
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "error": map[string]any{"code": -32601, "message": "method unavailable"}})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
}

func (tools *ciSkillTools) resolve(name string) (ciReadRoot, string, error) {
	key, relative, _ := strings.Cut(name, "/")
	root, ok := tools.roots[key]
	if !ok || relative != "" && !fs.ValidPath(relative) || strings.Contains(name, "\\") || path.IsAbs(name) {
		return ciReadRoot{}, "", errors.New("use an approved logical input path")
	}
	if root.file != "" {
		if relative != "" {
			return ciReadRoot{}, "", errors.New("this input is a single file")
		}
		relative = root.file
	}
	if relative == "" {
		relative = "."
	}
	if slices.Contains(strings.Split(relative, "/"), ".git") {
		return ciReadRoot{}, "", errors.New("Git metadata is outside the read scope")
	}
	return root, relative, nil
}

func ciReadText(root *os.Root, name string) (string, error) {
	file, err := (ciReadFS{root}).Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("input must be a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(file, (8<<20)+1))
	if err != nil {
		return "", err
	}
	if len(raw) > 8<<20 || !utf8.Valid(raw) || strings.IndexByte(string(raw), 0) >= 0 {
		return "", errors.New("input is too large or is not readable text")
	}
	return string(raw), nil
}

func (tools *ciSkillTools) read(name string, offset, limit int) (any, error) {
	root, relative, err := tools.resolve(name)
	if err != nil {
		return nil, err
	}
	if offset < 0 || limit < 0 || limit > 500 {
		return nil, errors.New("offset must be nonnegative and limit at most 500")
	}
	if limit == 0 {
		limit = 200
	}
	info, err := root.root.Stat(filepath.FromSlash(relative))
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		entries, err := fs.ReadDir(ciReadFS{root.root}, relative)
		if err != nil {
			return nil, err
		}
		names := []string{}
		for _, entry := range entries {
			if entry.Name() == ".git" || entry.Type()&fs.ModeSymlink != 0 {
				continue
			}
			n := entry.Name()
			if entry.IsDir() {
				n += "/"
			}
			names = append(names, n)
		}
		start := min(offset, len(names))
		end := min(start+limit, len(names))
		return map[string]any{"entries": names[start:end], "nextOffset": end, "complete": end == len(names)}, nil
	}
	text, err := ciReadText(root.root, relative)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(text, "\n")
	start := min(offset, len(lines))
	end := min(start+limit, len(lines))
	rows := []string{}
	for index := start; index < end; index++ {
		line := lines[index]
		if len(line) > 64<<10 {
			end := 4000
			for !utf8.RuneStart(line[end]) {
				end--
			}
			line = line[:end] + "… [line truncated]"
		}
		rows = append(rows, fmt.Sprintf("%d: %s", index+1, line))
	}
	return map[string]any{"lines": rows, "nextOffset": end, "complete": end == len(lines)}, nil
}

func (tools *ciSkillTools) search(ctx context.Context, name, query string, offset int) (any, error) {
	root, relative, err := tools.resolve(name)
	if err != nil {
		return nil, err
	}
	if query == "" || len(query) > 256 || offset < 0 {
		return nil, errors.New("provide a literal query up to 256 bytes and a nonnegative offset")
	}
	matches := []map[string]any{}
	seen, files := 0, 0
	complete := true
	err = fs.WalkDir(ciReadFS{root.root}, relative, func(filename string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, errCISourceExcluded) && filename != relative && entry != nil && entry.IsDir() {
				return fs.SkipDir
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			complete = false
			return nil
		}
		files++
		if files > 10000 {
			complete = false
			return fs.SkipAll
		}
		text, err := ciReadText(root.root, filename)
		if err != nil {
			if errors.Is(err, errCISourceExcluded) {
				return nil
			}
			complete = false
			return nil
		}
		for index, line := range strings.Split(text, "\n") {
			if strings.Contains(line, query) {
				seen++
				if seen <= offset {
					continue
				}
				if len(matches) == 100 {
					complete = false
					return fs.SkipAll
				}
				if len(line) > 4000 {
					line = line[:4000]
				}
				logical := strings.SplitN(name, "/", 2)[0]
				if root.file == "" {
					logical = path.Join(logical, filename)
				}
				matches = append(matches, map[string]any{"path": logical, "line": index + 1, "text": line})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"matches": matches, "nextOffset": offset + len(matches), "complete": complete}, nil
}

// WalkDir and ReadDir must use the same nonblocking descriptor checks as file reads.
type ciReadFS struct{ root *os.Root }

func (source ciReadFS) Open(name string) (fs.File, error) {
	_, excluded, err := SourceFileInfo(source.root, filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	if excluded {
		return nil, errCISourceExcluded
	}
	file, err := openReadOnlyFile(source.root, filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.New("CI inputs must be regular files or directories")
	}
	return file, nil
}
