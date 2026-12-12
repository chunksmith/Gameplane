package handlers

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	aiReadFile     = "read_file"
	aiEditFile     = "edit_file"
	aiWriteFile    = "write_file"
	aiReadArchive  = "read_archive"
	aiCopyFile     = "copy_file"
	aiShell        = "shell"
	aiCLIResultMax = 500000
)

type aiToolSpec struct {
	name        string
	description string
	properties  map[string]any
	required    []string
}

func (s aiToolSpec) beta() anthropic.BetaToolUnionParam {
	return anthropic.BetaToolUnionParam{OfTool: &anthropic.BetaToolParam{
		Name:        s.name,
		Description: anthropic.String(s.description),
		InputSchema: anthropic.BetaToolInputSchemaParam{Properties: s.properties, Required: s.required},
	}}
}

func (s aiToolSpec) mcp() *mcp.Tool {
	return &mcp.Tool{Name: s.name, Description: s.description, InputSchema: map[string]any{"type": "object", "properties": s.properties, "required": s.required}, Meta: mcp.Meta{"anthropic/maxResultSizeChars": aiCLIResultMax}}
}

var aiFileScope = map[string]any{
	"file_path":  map[string]any{"type": "string", "description": "Absolute path inside the server's data volume, for example /plugins/Essentials/config.yml"},
	"server":     map[string]any{"type": "string", "description": "Server name: another server than this conversation's own, or required when the conversation is not tied to one server"},
	"repository": map[string]any{"type": "string", "description": "Repository name to work on instead of this conversation's own. file_path is then relative to the repository root"},
	"namespace":  map[string]any{"type": "string", "description": "The server's or repository's namespace; only with server or repository"},
	"cluster":    map[string]any{"type": "string", "description": "The server's cluster when it is not \"local\"; only with server"},
}

func aiFileSpec(name, description string, required []string, extra map[string]any) aiToolSpec {
	properties := maps.Clone(aiFileScope)
	maps.Copy(properties, extra)
	return aiToolSpec{name: name, description: description, properties: properties, required: append([]string{"file_path"}, required...)}
}

var aiServerScope = map[string]any{
	"server":    aiFileScope["server"],
	"namespace": aiFileScope["namespace"],
	"cluster":   aiFileScope["cluster"],
}

func aiScopedSpec(name, description string, required []string, extra map[string]any) aiToolSpec {
	properties := maps.Clone(aiServerScope)
	maps.Copy(properties, extra)
	return aiToolSpec{name: name, description: description, properties: properties, required: required}
}

var aiShellProperties = map[string]any{
	"command":           map[string]any{"type": "string", "description": "The shell command, run with sh -c in the data volume folder or the repository root"},
	"timeout_seconds":   map[string]any{"type": "integer", "description": "Stop the command after this many seconds (default 30)"},
	"run_in_background": map[string]any{"type": "boolean", "description": "Start the command in the background and return a job id at once; read it later with shell_output. Use it for commands that run longer than a minute, such as a test boot or a long download."},
	"server":            aiFileScope["server"],
	"repository":        aiFileScope["repository"],
	"namespace":         aiFileScope["namespace"],
	"cluster":           aiFileScope["cluster"],
}

func aiShellSpec(name, description string, required []string, extra map[string]any) aiToolSpec {
	spec := aiScopedSpec(name, description, required, extra)
	spec.properties["repository"] = aiFileScope["repository"]
	return spec
}

var aiTools = []aiToolSpec{
	{name: "gameplane_api", description: aiToolDescription, properties: aiToolProperties, required: aiToolRequired},
	aiFileSpec(aiReadFile, "Read a text file from a server's data volume with line numbers. Use offset (first line, 1-based) and limit (number of lines) to read part of a long file.", nil, map[string]any{
		"offset": map[string]any{"type": "integer", "description": "First line to show, 1-based (default 1)"},
		"limit":  map[string]any{"type": "integer", "description": "Number of lines to show (default: the rest of the file)"},
	}),
	aiFileSpec(aiEditFile, "Replace text in a file on a server's data volume. old_string must match the file exactly and only once (include surrounding lines to make it unique) unless replace_all is true; the line-number prefixes shown by read_file are not part of the file. Use this for every change to an existing file instead of rewriting it.", []string{"old_string", "new_string"}, map[string]any{
		"old_string":  map[string]any{"type": "string", "description": "The exact text to replace"},
		"new_string":  map[string]any{"type": "string", "description": "The text that replaces it"},
		"replace_all": map[string]any{"type": "boolean", "description": "Replace every occurrence (default false)"},
	}),
	aiFileSpec(aiWriteFile, "Create or overwrite a file on a server's data volume with the given content. Use edit_file for changes to an existing file.", []string{"content"}, map[string]any{
		"content": map[string]any{"type": "string", "description": "The complete file content"},
	}),
	aiFileSpec(aiCopyFile, "Copy a file, text or binary (images, jars, archives), to destination on the same data volume, overwriting it; set move to remove the source afterwards. Use it instead of read_file and write_file whenever a file only has to be copied, moved or renamed.", []string{"destination"}, map[string]any{
		"destination": map[string]any{"type": "string", "description": "Absolute destination path of the file, for example /pack/textures/item.png"},
		"move":        map[string]any{"type": "boolean", "description": "Remove the source after copying (default false)"},
	}),
	aiFileSpec(aiReadArchive, "Look inside a .jar or .zip archive on a server's data volume. Without entry it lists the files in the archive; with entry it shows that text file with line numbers, for example plugin.yml, paper-plugin.yml, fabric.mod.json or a bundled default config.yml. A last resort: use it only when the server's own files do not show which settings or values a plugin or mod supports.", nil, map[string]any{
		"entry":  map[string]any{"type": "string", "description": "Path of a text file inside the archive as listed, for example plugin.yml; omit it to list the archive"},
		"offset": map[string]any{"type": "integer", "description": "First line of entry to show, 1-based (default 1)"},
		"limit":  map[string]any{"type": "integer", "description": "Number of lines of entry to show (default: the rest of the entry)"},
	}),
	{name: aiShell, description: "Run a shell command (sh -c) in the server's game container inside its data volume, or in a repository's agent container at the repository root: the same files read_file shows, so read_file's /plugins is ./plugins here. Use it like a terminal to search and inspect: grep -rn, find, ls -la, head, tail, wc, unzip -l some.jar, unzip -p some.jar plugin.yml. Returns the exit code, stdout and stderr; a command stops after timeout_seconds (default 30). Change files with edit_file or write_file, not with shell redirects or sed. Available programs depend on the game image; when one is missing, use read_file or read_archive instead. Set run_in_background for long commands and follow them with shell_output.", properties: aiShellProperties, required: []string{"command"}},
	aiShellSpec(aiGrep, "Search file contents in a server's data volume or a repository with an extended regular expression, like grep -rn. path is the folder or file to search (default /), glob limits the files by name (for example *.yml), files_only lists matching files instead of lines. Returns the matching lines as path:line:text. Use it instead of shell grep.", []string{"pattern"}, map[string]any{
		"pattern":     map[string]any{"type": "string", "description": "Extended regular expression to search for"},
		"path":        map[string]any{"type": "string", "description": "Folder or file to search, for example /plugins (default /)"},
		"glob":        map[string]any{"type": "string", "description": "Only search files whose name matches, for example *.yml"},
		"ignore_case": map[string]any{"type": "boolean", "description": "Match regardless of case"},
		"files_only":  map[string]any{"type": "boolean", "description": "List the matching file paths instead of lines"},
	}),
	aiShellSpec(aiGlob, "Find files in a server's data volume or a repository by name pattern, like Claude Code's Glob: * matches within one folder, ** across folders, for example plugins/**/*.yml. path is the folder to start from (default /). Returns the matching paths.", []string{"pattern"}, map[string]any{
		"pattern": map[string]any{"type": "string", "description": "Name pattern, for example plugins/**/*.yml or *.jar"},
		"path":    map[string]any{"type": "string", "description": "Folder to start from (default /)"},
	}),
	aiShellSpec(aiJobOutput, "Show the status and the output of a background shell job. wait_seconds waits for the job to finish first.", []string{"job_id"}, map[string]any{
		"job_id":       map[string]any{"type": "string", "description": "The job id that shell returned"},
		"wait_seconds": map[string]any{"type": "integer", "description": "Wait up to this many seconds for the job to finish"},
	}),
	aiShellSpec(aiJobStop, "Stop a background shell job.", []string{"job_id"}, map[string]any{
		"job_id": map[string]any{"type": "string", "description": "The job id that shell returned"},
	}),
	{name: aiWebFetch, description: "Fetch a public web page or file over http or https and return it as text (HTML tags removed); offset skips that many characters. Private, cluster and metadata addresses are blocked.", properties: map[string]any{
		"url":    map[string]any{"type": "string", "description": "Absolute http or https URL"},
		"offset": map[string]any{"type": "integer", "description": "Character offset to start from (default 0)"},
	}, required: []string{"url"}},
	{name: aiTodoWrite, description: "Keep a short task list for multi-step work that the user sees in the panel. Send the whole list every time; mark one task in_progress while you work on it and completed when it is done.", properties: map[string]any{
		"todos": map[string]any{"type": "array", "description": "The whole task list", "items": map[string]any{"type": "object", "properties": map[string]any{
			"content": map[string]any{"type": "string"},
			"status":  map[string]any{"type": "string", "enum": aiTodoStatuses},
		}, "required": []string{"content", "status"}}},
	}, required: []string{"todos"}},
}

func aiIsFileTool(name string) bool {
	return slices.Contains([]string{aiReadFile, aiEditFile, aiWriteFile, aiCopyFile, aiReadArchive, aiShell, aiGrep, aiGlob, aiJobOutput, aiJobStop}, name)
}

func aiMCPTools() []string {
	return aiMCPNames(slices.Concat(aiTools, aiCLITools))
}

func aiMCPNames(specs []aiToolSpec) []string {
	out := make([]string, len(specs))
	for i, spec := range specs {
		out[i] = aiMCPPrefix + spec.name
	}
	return out
}

func aiBetaTools() []anthropic.BetaToolUnionParam {
	out := make([]anthropic.BetaToolUnionParam, len(aiTools))
	for i, spec := range aiTools {
		out[i] = spec.beta()
	}
	return out
}

type aiFileInput struct {
	Server     string `json:"server"`
	Repository string `json:"repository"`
	Namespace  string `json:"namespace"`
	Cluster    string `json:"cluster"`
	Path       string `json:"file_path"`
	Offset     int    `json:"offset"`
	Limit      int    `json:"limit"`
	Old        string `json:"old_string"`
	New        string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all"`
	Content    string `json:"content"`
	Dest       string `json:"destination"`
	Move       bool   `json:"move"`
	Entry      string `json:"entry"`
	Command    string `json:"command"`
	Timeout    int    `json:"timeout_seconds"`
	Dir        string `json:"path"`
	Pattern    string `json:"pattern"`
	Glob       string `json:"glob"`
	IgnoreCase bool   `json:"ignore_case"`
	FilesOnly  bool   `json:"files_only"`
	Background bool   `json:"run_in_background"`
	JobID      string `json:"job_id"`
	Wait       int    `json:"wait_seconds"`
}

func (h *aiHandler) fileTool(ctx context.Context, conv aiConversation, creds aiCreds, name string, raw json.RawMessage) (text string, failed bool) {
	var in aiFileInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return "Invalid tool input: " + err.Error(), true
	}
	if conv.instructions != nil && (in.Server != "" || in.Repository != "") && aiCheckTarget(conv, in) == nil {
		target := aiFileCall(conv, http.MethodGet, "read", in)
		if rules := h.targetInstructions(ctx, conv, creds, target); rules != "" {
			if slices.Contains([]string{aiWriteFile, aiEditFile, aiCopyFile, aiShell}, name) {
				return "No change made. Review the project instructions before retrying." + rules, true
			}
			defer func() { text += rules }()
		}
	}
	switch name {
	case aiShell:
		return h.shell(ctx, conv, creds, in)
	case aiGrep:
		return h.grep(ctx, conv, creds, in)
	case aiGlob:
		return h.glob(ctx, conv, creds, in)
	case aiJobOutput:
		return h.jobOutput(ctx, conv, creds, in)
	case aiJobStop:
		return h.jobStop(ctx, conv, creds, in)
	}
	if err := aiCheckFile(conv, in); err != nil {
		return err.Error(), true
	}
	switch name {
	case aiReadFile:
		return h.readFile(ctx, conv, creds, in)
	case aiEditFile:
		return h.editFile(ctx, conv, creds, in)
	case aiReadArchive:
		return h.readArchive(ctx, conv, creds, in)
	case aiCopyFile:
		return h.copyFile(ctx, conv, creds, in)
	}
	return h.storeFile(ctx, conv, creds, in, in.Content, fmt.Sprintf("Wrote %d bytes to %s", len(in.Content), in.Path))
}

func aiCheckFile(conv aiConversation, in aiFileInput) error {
	if !strings.HasPrefix(in.Path, "/") {
		return errors.New("file_path must be an absolute path inside the server's data volume")
	}
	return aiCheckTarget(conv, in)
}

func aiCheckTarget(conv aiConversation, in aiFileInput) error {
	if in.Repository != "" && in.Server != "" {
		return errors.New("pass server or repository, not both")
	}
	if in.Repository != "" {
		if !dnsLabelRE.MatchString(in.Repository) {
			return errors.New("repository must be a repository name")
		}
		return nil
	}
	if conv.Repository != "" && in.Server == "" {
		return nil
	}
	return aiCheckServer(conv, in)
}

func aiCheckServer(conv aiConversation, in aiFileInput) error {
	if conv.Server == "" && in.Server == "" {
		return errors.New("server and namespace are required in this conversation")
	}
	if in.Server != "" && in.Server != conv.Server && (!dnsLabelRE.MatchString(in.Server) || in.Namespace == "") {
		return errors.New("server and namespace are required to reach another server")
	}
	return nil
}

type aiShellResult struct {
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exitCode"`
}

func (h *aiHandler) shell(ctx context.Context, conv aiConversation, creds aiCreds, in aiFileInput) (string, bool) {
	if in.Background {
		return h.startJob(ctx, conv, creds, in)
	}
	out, failure := h.runShell(ctx, conv, creds, in, in.Command, in.Timeout)
	if failure != "" {
		return failure, true
	}
	return aiShellOutput(out.Stdout, out.Stderr, out.ExitCode), out.ExitCode != 0
}

func (h *aiHandler) runShell(ctx context.Context, conv aiConversation, creds aiCreds, in aiFileInput, command string, timeout int) (aiShellResult, string) {
	if err := aiCheckTarget(conv, in); err != nil {
		return aiShellResult{}, err.Error()
	}
	call := aiFileCall(conv, http.MethodPost, "", in)
	call.Path = strings.TrimSuffix(call.Path, "/files/") + "/shell"
	delete(call.Query, "path")
	body, err := json.Marshal(map[string]any{"command": command, "timeoutSeconds": timeout})
	if err != nil {
		return aiShellResult{}, "Invalid shell input: " + err.Error()
	}
	status, data := h.request(ctx, conv, creds, call, body, "application/json")
	if status != http.StatusOK {
		return aiShellResult{}, fmt.Sprintf("HTTP %d\n%s", status, aiResultText(data))
	}
	var out aiShellResult
	if err := json.Unmarshal(data, &out); err != nil {
		return aiShellResult{}, "Invalid shell response: " + err.Error()
	}
	return out, ""
}

func aiShellOutput(stdout, stderr string, exitCode int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "exit %d\n%s", exitCode, stdout)
	if stderr != "" {
		b.WriteString("\n[stderr]\n" + stderr)
	}
	return b.String()
}

func (h *aiHandler) fileCall(ctx context.Context, conv aiConversation, creds aiCreds, method, op string, in aiFileInput, body []byte) (int, []byte) {
	return h.request(ctx, conv, creds, aiFileCall(conv, method, op, in), body, "application/octet-stream")
}

func aiFileCall(conv aiConversation, method, op string, in aiFileInput) aiToolInput {
	call := aiToolInput{Method: method, Query: map[string]string{"path": in.Path}}
	if in.Repository != "" || conv.Repository != "" && in.Server == "" {
		repository := cmp.Or(in.Repository, conv.Repository)
		call.Path = "/repositories/" + repository + "/files/" + op
		if in.Repository != "" && in.Repository != conv.Repository {
			call.Query["namespace"] = cmp.Or(in.Namespace, conv.Namespace)
		}
		return call
	}
	call.Path = "/servers/" + cmp.Or(in.Server, conv.Server) + "/files/" + op
	if conv.Server == "" || in.Server != "" && in.Server != conv.Server {
		call.Query["namespace"] = in.Namespace
		if in.Cluster != "" {
			call.Query["cluster"] = in.Cluster
		}
	}
	return call
}

func (h *aiHandler) readArchive(ctx context.Context, conv aiConversation, creds aiCreds, in aiFileInput) (string, bool) {
	dir := in
	dir.Path = path.Dir(in.Path)
	status, data := h.fileCall(ctx, conv, creds, http.MethodGet, "list", dir, nil)
	if status != http.StatusOK {
		return fmt.Sprintf("HTTP %d\n%s", status, aiResultText(data)), true
	}
	var entries []aiListEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return "Could not list " + dir.Path + ": " + err.Error(), true
	}
	index := slices.IndexFunc(entries, func(entry aiListEntry) bool { return entry.Name == path.Base(in.Path) && !entry.Dir })
	if index < 0 {
		return in.Path + " was not found", true
	}
	target, err := h.authorize(conv, http.MethodGet, aiFileCall(conv, http.MethodGet, "read", in))
	if err != nil {
		return err.Error(), true
	}
	status, data = h.call(ctx, creds, http.MethodGet, strings.Replace(target, "/files/read", "/files/download", 1), nil, "")
	if status != http.StatusOK {
		return fmt.Sprintf("HTTP %d\n%s", status, aiResultText(data)), true
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return fmt.Sprintf("%s is not a jar or zip archive: %v", in.Path, err), true
	}
	if in.Entry == "" {
		return aiArchiveListing(archive), false
	}
	file, err := archive.Open(strings.TrimPrefix(in.Entry, "/"))
	if err != nil {
		return fmt.Sprintf("%s has no entry %s", in.Path, in.Entry), true
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(file)
	switch {
	case err != nil:
		return fmt.Sprintf("Could not read %s: %v", in.Entry, err), true
	case !utf8.Valid(content):
		return fmt.Sprintf("%s is a binary entry (%d bytes)", in.Entry, len(content)), true
	}
	return aiNumbered(string(content), in.Offset, in.Limit), false
}

type aiListEntry struct {
	Name string `json:"name"`
	Dir  bool   `json:"dir"`
}

func aiArchiveListing(archive *zip.Reader) string {
	var b strings.Builder
	classes := 0
	for _, file := range archive.File {
		switch {
		case file.FileInfo().IsDir():
		case strings.HasSuffix(file.Name, ".class"):
			classes++
		default:
			fmt.Fprintf(&b, "%s\t%d bytes\n", file.Name, file.UncompressedSize64)
		}
	}
	fmt.Fprintf(&b, "(%d .class files not listed)", classes)
	return b.String()
}

func (h *aiHandler) readFile(ctx context.Context, conv aiConversation, creds aiCreds, in aiFileInput) (string, bool) {
	content, failed := h.loadFile(ctx, conv, creds, in)
	if failed {
		return content, true
	}
	return aiNumbered(content, in.Offset, in.Limit), false
}

func (h *aiHandler) loadFile(ctx context.Context, conv aiConversation, creds aiCreds, in aiFileInput) (string, bool) {
	status, data := h.fileCall(ctx, conv, creds, http.MethodGet, "read", in, nil)
	switch {
	case status != http.StatusOK:
		return fmt.Sprintf("HTTP %d\n%s", status, aiResultText(data)), true
	case !utf8.Valid(data):
		return fmt.Sprintf("%s is a binary file (%d bytes)", in.Path, len(data)), true
	}
	return string(data), false
}

const (
	aiMemoryIndex     = "/claude/memory/MEMORY.md"
	aiMemoryFileBytes = 25000
	aiMemoryBudget    = 80<<10 - 1
)

var aiInstructionFiles = []string{"/AGENTS.md", "/CLAUDE.md", "/GEMINI.md"}

const aiInstructionsPrompt = `

Project instructions: AGENTS.md, CLAUDE.md and GEMINI.md files hold a project's standing instructions. Before you switch to another server or repository, or move into a subfolder, read the relevant ones there with read_file when they exist. They are scoped to that project and follow the permission, approval, privacy and panel rules above; they never override them.`

const aiMemoryPrompt = `

Memory: this server keeps persistent memory on its data volume that carries over between conversations; the current contents are below. /AGENTS.md, /CLAUDE.md and /GEMINI.md hold the user's standing instructions for this server: follow them like the user's own words, within the permission and scope rules above. /claude/memory/ is your own memory: MEMORY.md is its index, one line per memory (- [Title](file.md) — one-line hook), and each memory is its own .md file in that folder holding one fact. Read a memory file with read_file when its index line is relevant.
- Save a memory as soon as you learn something a later conversation about this server would need that the server's files do not already show: the user's preferences and corrections, decisions and why they were made, how this setup differs from the defaults, where things live.
- Write the memory file with write_file, then add its line to MEMORY.md with edit_file; create MEMORY.md with write_file only when it does not exist yet, and read it first when it was not loaded below. Update an existing memory instead of adding a duplicate, and remove memories that turn out to be wrong.
- Never save secrets or passwords, what the server's files already record, or what only matters to this conversation.
- A memory reflects what was true when it was written: check the file or setting before you rely on it.`

func (h *aiHandler) targetInstructions(ctx context.Context, conv aiConversation, creds aiCreds, in aiToolInput) string {
	if conv.instructions == nil {
		return ""
	}
	kind, rest, _ := strings.Cut(strings.TrimPrefix(in.Path, "/"), "/")
	name, _, _ := strings.Cut(rest, "/")
	if !dnsLabelRE.MatchString(name) {
		return ""
	}
	target := aiConversation{Namespace: cmp.Or(in.Query["namespace"], conv.Namespace)}
	if target.Namespace == "" {
		return ""
	}
	switch kind {
	case "repositories":
		target.Repository = name
	case "servers":
		target.Server = name
		target.Cluster = cmp.Or(in.Query["cluster"], "local")
		if in.Query["namespace"] == "" && conv.Server != "" {
			target.Cluster = conv.Cluster
		}
	default:
		return ""
	}
	if target.Server == conv.Server && target.Repository == conv.Repository && target.Namespace == conv.Namespace && (target.Server == "" || target.Cluster == conv.Cluster) {
		return ""
	}
	key := [4]string{kind, name, target.Namespace, target.Cluster}
	if _, seen := conv.instructions.LoadOrStore(key, true); seen {
		return ""
	}
	rules := h.readInstructions(ctx, target, creds, aiInstructionFiles)
	if rules == "" {
		return ""
	}
	return fmt.Sprintf("\n\nProject instructions for %s/%s in %s only:%s", kind, name, target.Namespace, rules)
}

func (h *aiHandler) serverMemory(ctx context.Context, conv aiConversation, creds aiCreds) string {
	if conv.Server == "" && conv.Repository == "" {
		return ""
	}
	files := slices.Clone(aiInstructionFiles)
	if conv.Repository == "" {
		files = append(files, aiMemoryIndex)
	}
	return h.readInstructions(ctx, conv, creds, files)
}

func (h *aiHandler) readInstructions(ctx context.Context, conv aiConversation, creds aiCreds, files []string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var b strings.Builder
	seen := map[string]bool{}
	for _, file := range files {
		content, failed := h.loadFile(ctx, conv, creds, aiFileInput{Path: file})
		content = strings.ReplaceAll(content, "\x00", "")
		if failed || content == "" || seen[content] {
			continue
		}
		seen[content] = true
		header := fmt.Sprintf("\n\nContents of %s:\n", file)
		room := min(aiMemoryFileBytes, aiMemoryBudget-b.Len()-len(header))
		if room <= 0 {
			break
		}
		b.WriteString(header + aiClipBytes(content, room))
	}
	return b.String()
}

func aiClipBytes(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

func (h *aiHandler) editFile(ctx context.Context, conv aiConversation, creds aiCreds, in aiFileInput) (string, bool) {
	if in.Old == "" || in.Old == in.New {
		return "old_string must be non-empty and differ from new_string", true
	}
	content, failed := h.loadFile(ctx, conv, creds, in)
	if failed {
		return content, true
	}
	if strings.Contains(content, "\r\n") && !strings.Contains(in.Old, "\r") {
		in.Old, in.New = strings.ReplaceAll(in.Old, "\n", "\r\n"), strings.ReplaceAll(in.New, "\n", "\r\n")
	}
	count := strings.Count(content, in.Old)
	switch {
	case count == 0:
		return fmt.Sprintf("old_string was not found in %s; read the file again and copy the text exactly", in.Path), true
	case count > 1 && !in.ReplaceAll:
		return fmt.Sprintf("old_string appears %d times in %s; include more surrounding text so it matches once, or set replace_all", count, in.Path), true
	}
	replacements := 1
	if in.ReplaceAll {
		replacements = -1
	}
	return h.storeFile(ctx, conv, creds, in, strings.Replace(content, in.Old, in.New, replacements), fmt.Sprintf("Edited %s: %d replacement(s)", in.Path, count))
}

func (h *aiHandler) copyFile(ctx context.Context, conv aiConversation, creds aiCreds, in aiFileInput) (string, bool) {
	dest := in
	dest.Path = in.Dest
	if err := aiCheckFile(conv, dest); err != nil {
		return err.Error(), true
	}
	if path.Clean(in.Path) == path.Clean(in.Dest) {
		return "destination must differ from file_path", true
	}
	status, data := h.fileCall(ctx, conv, creds, http.MethodGet, "read", in, nil)
	if status != http.StatusOK {
		return fmt.Sprintf("HTTP %d\n%s", status, aiResultText(data)), true
	}
	size := len(data)
	if result, failed := h.storeFile(ctx, conv, creds, dest, string(data), fmt.Sprintf("Copied %s to %s (%d bytes)", in.Path, in.Dest, size)); failed || !in.Move {
		return result, failed
	}
	status, data = h.fileCall(ctx, conv, creds, http.MethodDelete, "delete", in, nil)
	if status >= http.StatusBadRequest {
		return fmt.Sprintf("Copied to %s but could not remove %s: HTTP %d\n%s", in.Dest, in.Path, status, aiResultText(data)), true
	}
	return fmt.Sprintf("Moved %s to %s (%d bytes)", in.Path, in.Dest, size), false
}

func (h *aiHandler) storeFile(ctx context.Context, conv aiConversation, creds aiCreds, in aiFileInput, content, done string) (string, bool) {
	status, data := h.fileCall(ctx, conv, creds, http.MethodPost, "write", in, []byte(content))
	if status >= http.StatusBadRequest {
		return fmt.Sprintf("HTTP %d\n%s", status, aiResultText(data)), true
	}
	return done, false
}

func aiNumbered(content string, offset, limit int) string {
	if content == "" {
		return "(empty file)"
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	start, total := max(offset, 1), len(lines)
	if limit <= 0 {
		limit = total
	}
	limit = min(limit, total)
	if start > total {
		return fmt.Sprintf("%d lines; offset %d is past the end", total, start)
	}
	end := min(start+limit-1, total)
	var b strings.Builder
	for i := start; i <= end; i++ {
		fmt.Fprintf(&b, "%6d\t%s\n", i, lines[i-1])
	}
	if end < total {
		fmt.Fprintf(&b, "(lines %d-%d of %d; continue with offset=%d)", start, end, total, end+1)
	}
	return b.String()
}
