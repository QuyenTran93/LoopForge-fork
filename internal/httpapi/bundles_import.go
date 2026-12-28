package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/locale"
	"agentflow/internal/repo"

	"github.com/gin-gonic/gin"
)

// bundleImportBodyLimit bounds an import request: the 64 MiB bundle plus
// room for target, decisions and secrets.
const bundleImportBodyLimit = domain.BundleMaxBytes + 1<<20

// bundleImportConcurrency bounds the imports planned at once: each holds a
// bundle of up to domain.BundleMaxBytes and its decoded definitions.
const bundleImportConcurrency = 2

var bundleImportSlots = make(chan struct{}, bundleImportConcurrency)

// bundleImportReadConcurrency bounds the import bodies read and held at once,
// before the access check and while waiting for an import slot: at most this
// many bodies of up to bundleImportBodyLimit are in memory. Each caller (user,
// or client address without one) runs one import or preview at a time, from
// reading its body until it is planned or written, so one caller cannot take
// every read slot.
const bundleImportReadConcurrency = 4

var (
	bundleImportReadSlots = make(chan struct{}, bundleImportReadConcurrency)
	bundleImportCallers   sync.Map // caller key -> struct{}: an import being read, planned or written
)

// bundleImportSlotWait bounds how long an import waits for a slot; after it
// the request gets 503 bundle_import_busy with Retry-After.
var bundleImportSlotWait = 15 * time.Second

// bundleImportBodyReadTimeout bounds reading the request body, so a slow or
// stalled client cannot keep the handler (and its memory) forever.
var bundleImportBodyReadTimeout = 2 * time.Minute

// bundleImportResponseWriteTimeout bounds writing the plan or result, which
// happens after every slot is released, so a client that does not read its
// response only holds its own connection, and not for long.
var bundleImportResponseWriteTimeout = 2 * time.Minute

// bundleImportMaxPlanResponse caps the encoded plan (a variable for tests).
var bundleImportMaxPlanResponse = domain.BundleImportMaxPlanResponseBytes

// acquireBundleImport waits, at most bundleImportSlotWait, for an import
// slot. It is called after the body was read and access to the target was
// checked, so a slot is only held by an authorized caller whose body is
// already in memory. On failure it writes the response (503 when busy) and
// returns false.
func acquireBundleImport(c *gin.Context) (release func(), ok bool) {
	return acquireBundleSlot(c, bundleImportSlots, "too many bundle imports are running; retry later")
}

// acquireBundleImportRead takes the caller's read slot and one of the global
// read slots before the body is read. On failure it writes the response (503
// when busy) and returns false.
func (h *bundleHandlers) acquireBundleImportRead(c *gin.Context) (release func(), ok bool) {
	key := "ip:" + c.ClientIP()
	if id := h.bundleCallerID(c); id > 0 {
		key = "user:" + bundleUserKey(id)
	}
	if _, busy := bundleImportCallers.LoadOrStore(key, struct{}{}); busy {
		bundleImportBusy(c, "another bundle import of yours is still running; retry when it is done")
		return nil, false
	}
	slot, ok := acquireBundleSlot(c, bundleImportReadSlots, "too many bundle imports are being received; retry later")
	if !ok {
		bundleImportCallers.Delete(key)
		return nil, false
	}
	return func() {
		slot()
		bundleImportCallers.Delete(key)
	}, true
}

func acquireBundleSlot(c *gin.Context, slots chan struct{}, busy string) (release func(), ok bool) {
	timer := time.NewTimer(bundleImportSlotWait)
	defer timer.Stop()
	select {
	case slots <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-slots }) }, true
	case <-timer.C:
		bundleImportBusy(c, busy)
		return nil, false
	case <-c.Request.Context().Done():
		return nil, false
	}
}

func bundleImportBusy(c *gin.Context, msg string) {
	c.Header("Retry-After", strconv.Itoa(int((bundleImportSlotWait+time.Second-1)/time.Second)))
	bundleError(c, http.StatusServiceUnavailable, &domain.BundleError{Code: domain.BundleErrImportBusy, Message: msg})
}

// bundleDeadlineUnsupported records the writer types that reported
// http.ErrNotSupported, so each is logged once.
var bundleDeadlineUnsupported sync.Map

// setBundleImportDeadline sets a read or write deadline on the connection.
// Not every ResponseWriter supports deadlines (test recorders do not; a
// wrapper without Unwrap hides the connection); the server's own timeouts
// still apply then. Errors are logged (ErrNotSupported once per writer type)
// so a lost bound does not go unnoticed.
func setBundleImportDeadline(c *gin.Context, read bool, at time.Time) {
	rc := http.NewResponseController(c.Writer)
	var err error
	if read {
		err = rc.SetReadDeadline(at)
	} else {
		err = rc.SetWriteDeadline(at)
	}
	switch {
	case err == nil:
	case errors.Is(err, http.ErrNotSupported):
		if _, seen := bundleDeadlineUnsupported.LoadOrStore(fmt.Sprintf("%T", c.Writer), true); !seen {
			log.Printf("bundle import: %T sets no connection deadline: %v", c.Writer, err)
		}
	default:
		log.Printf("bundle import: set deadline: %v", err)
	}
}

// writeBundleImportResponse writes the plan, the result or an error under a
// write deadline. It runs after the import slots are released.
func writeBundleImportResponse(c *gin.Context, status int, body any) {
	setBundleImportDeadline(c, false, time.Now().Add(bundleImportResponseWriteTimeout))
	c.JSON(status, body)
}

// bundleHeldResponse keeps the response written while an import is read and
// planned (errors and 503 busy answers) in memory, so it is sent after the
// import slots are released and under a write deadline: a client that does
// not read its response never holds a slot. The bodies held are small error
// objects; the plan and the result are written by writeBundleImportResponse.
type bundleHeldResponse struct {
	gin.ResponseWriter // the real writer; headers go straight to its map
	status             int
	body               []byte
}

func (w *bundleHeldResponse) WriteHeader(code int) {
	if code > 0 && w.status == 0 {
		w.status = code
	}
}

func (w *bundleHeldResponse) WriteHeaderNow() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
}

func (w *bundleHeldResponse) Write(p []byte) (int, error) {
	w.WriteHeaderNow()
	w.body = append(w.body, p...)
	return len(p), nil
}

func (w *bundleHeldResponse) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

func (w *bundleHeldResponse) Status() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

func (w *bundleHeldResponse) Size() int {
	if w.status == 0 {
		return -1
	}
	return len(w.body)
}

func (w *bundleHeldResponse) Written() bool { return w.status != 0 }

func (w *bundleHeldResponse) Flush() {} // nothing is sent before release

// Unwrap lets http.ResponseController set the body read deadline on the
// real connection.
func (w *bundleHeldResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// holdBundleImportResponse replaces c.Writer with a bundleHeldResponse until
// sendHeld runs.
func holdBundleImportResponse(c *gin.Context) *bundleHeldResponse {
	held := &bundleHeldResponse{ResponseWriter: c.Writer}
	c.Writer = held
	return held
}

// restore puts the real writer back on c.
func (w *bundleHeldResponse) restore(c *gin.Context) {
	if c.Writer == gin.ResponseWriter(w) {
		c.Writer = w.ResponseWriter
	}
}

// send restores the real writer and writes what was held, if anything,
// under the response write deadline.
func (w *bundleHeldResponse) send(c *gin.Context) {
	w.restore(c)
	if w.status == 0 {
		return
	}
	setBundleImportDeadline(c, false, time.Now().Add(bundleImportResponseWriteTimeout))
	c.Writer.WriteHeader(w.status)
	if len(w.body) > 0 {
		_, _ = c.Writer.Write(w.body)
	} else {
		c.Writer.WriteHeaderNow()
	}
}

type bundleImportBody struct {
	Bundle    json.RawMessage                        `json:"bundle"`
	Target    domain.BundleImportTarget              `json:"target"`
	Decisions map[string]domain.BundleImportDecision `json:"decisions"`
	Secrets   map[string]string                      `json:"secrets"`
}

// bundleImportBlocked is the 409 body of a commit whose plan is not OK.
type bundleImportBlocked struct {
	Code  string                  `json:"code"`
	Error string                  `json:"error"`
	Plan  domain.BundleImportPlan `json:"plan"`
}

// importPreview answers POST /api/bundles/import/preview: the import plan,
// without writing anything.
func (h *bundleHandlers) importPreview(c *gin.Context) {
	_, plan, release, ok := h.planImport(c)
	if !ok {
		return
	}
	defer release() // also on a panic; release runs once
	release()       // before the response: a slow reader holds no slot
	writeBundleImportResponse(c, http.StatusOK, plan)
}

// importCommit answers POST /api/bundles/import. It recomputes the plan from
// the same body and writes it in one transaction only when nothing blocks it.
func (h *bundleHandlers) importCommit(c *gin.Context) {
	_, plan, release, ok := h.planImport(c)
	if !ok {
		return
	}
	defer release() // also when ImportBundle panics; release runs once
	if !plan.OK {
		release()
		writeBundleImportResponse(c, http.StatusConflict, bundleImportBlocked{
			Code:  domain.BundleErrImportBlocked,
			Error: "the import has unresolved conflicts, missing dependencies or forbidden items; see plan.items",
			Plan:  plan,
		})
		return
	}
	result, err := h.repo.ImportBundle(plan.Writes)
	release() // the import is written; the response holds no slot
	if err != nil {
		setBundleImportDeadline(c, false, time.Now().Add(bundleImportResponseWriteTimeout))
		h.respondBundleImportError(c, err)
		return
	}
	h.recordBundleAssetEdits(c, plan.Writes)
	result.Skipped = []domain.BundleImportResultItem{}
	for _, item := range plan.Items {
		if item.Status == domain.BundleImportSkip {
			result.Skipped = append(result.Skipped, domain.BundleImportResultItem{Type: item.Type, ID: item.ID, TargetID: item.TargetID, StoredID: item.StoredID})
		}
	}
	result.Requirements, result.Warnings = plan.Requirements, plan.Warnings
	if len(plan.Writes.MCPServers) > 0 {
		// As after an MCP save or install: tracker sync uses MCP servers.
		h.configureSync(h.repo.SyncConfig())
	}
	writeBundleImportResponse(c, http.StatusOK, result)
}

// planImport decodes and verifies the request, checks access to the target
// and builds the plan. Access and item limits are checked on the raw bundle
// (a streaming count), before the bundle is decoded into definitions or
// hashed. The body is read under a deadline, holding a read slot (one per
// caller, a few in total); the import slot is taken after the access check,
// before the bundle is decoded.
//
// Every response written while planning (errors, 503 busy) is held and sent
// after both slots are released, under the response write deadline; on
// failure planImport returns false with the response sent. On success the
// caller must call release, which frees both slots exactly once, before
// writing the response, and should also defer it. A panic while planning
// releases the slots too.
func (h *bundleHandlers) planImport(c *gin.Context) (req domain.BundleImportRequest, plan domain.BundleImportPlan, release func(), ok bool) {
	var (
		once                       sync.Once
		readRelease, importRelease func()
	)
	releaseOnce := func() {
		once.Do(func() {
			if importRelease != nil {
				importRelease()
			}
			if readRelease != nil {
				readRelease()
			}
		})
	}
	held := holdBundleImportResponse(c)
	returned := false
	defer func() {
		switch {
		case !returned: // a panic: free the slots, let the recovery answer
			releaseOnce()
			held.restore(c)
		case !ok:
			releaseOnce()
			held.send(c)
		default:
			held.restore(c)
		}
	}()
	readRelease, ok = h.acquireBundleImportRead(c)
	if ok {
		req, plan, ok = h.planImportLocked(c, &importRelease)
	}
	returned = true
	if !ok {
		return req, plan, nil, false
	}
	return req, plan, releaseOnce, true
}

// planImportLocked is planImport after the read slot is taken. It stores the
// release of the import slot in importRelease as soon as the slot is taken.
func (h *bundleHandlers) planImportLocked(c *gin.Context, importRelease *func()) (domain.BundleImportRequest, domain.BundleImportPlan, bool) {
	var body bundleImportBody
	setBundleImportDeadline(c, true, time.Now().Add(bundleImportBodyReadTimeout))
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, bundleImportBodyLimit)
	dec := json.NewDecoder(c.Request.Body)
	err := dec.Decode(&body)
	if err == nil {
		// Read the body to its end under the deadline: a client that
		// declared more bytes than it sends must not make net/http wait
		// for them without a deadline after this handler is done.
		if _, tail := dec.Token(); tail != io.EOF {
			if tail == nil {
				tail = errors.New("unexpected data after the JSON object")
			}
			err = tail
		}
	}
	if err != nil {
		// The read deadline stays set: net/http drains or closes the rest of
		// a stalled body before the error is sent, and must not wait on it.
		// It is cleared only once the body was read to its end.
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			bundleError(c, http.StatusRequestEntityTooLarge, bundleTooLarge())
		} else {
			bundleError(c, http.StatusBadRequest, bundleInvalid("invalid request body: "+err.Error()))
		}
		return domain.BundleImportRequest{}, domain.BundleImportPlan{}, false
	}
	setBundleImportDeadline(c, true, time.Time{})
	if len(body.Bundle) > domain.BundleMaxBytes {
		bundleError(c, http.StatusRequestEntityTooLarge, bundleTooLarge())
		return domain.BundleImportRequest{}, domain.BundleImportPlan{}, false
	}
	req := domain.BundleImportRequest{Target: body.Target, Decisions: body.Decisions, Secrets: body.Secrets}
	if len(body.Bundle) == 0 || string(body.Bundle) == "null" {
		bundleError(c, http.StatusBadRequest, bundleInvalid("bundle is required"))
		return req, domain.BundleImportPlan{}, false
	}
	// The scan stops at the first count over a bound and when the client
	// goes away.
	shape, err := domain.ScanBundleShapeContext(c.Request.Context(), body.Bundle)
	if err != nil {
		bundleError(c, http.StatusBadRequest, bundleInvalid("invalid bundle: "+err.Error()))
		return req, domain.BundleImportPlan{}, false
	}
	opts, ok := h.importTarget(c, &req, shape.NonMCPAssets())
	if !ok {
		return req, domain.BundleImportPlan{}, false
	}
	release, ok := acquireBundleImport(c)
	if !ok {
		return req, domain.BundleImportPlan{}, false
	}
	*importRelease = release
	if msg := bundleImportBounds(shape, req); msg != "" {
		bundleError(c, http.StatusBadRequest, bundleInvalid(msg))
		return req, domain.BundleImportPlan{}, false
	}
	if err := json.Unmarshal(body.Bundle, &req.Bundle); err != nil {
		bundleError(c, http.StatusBadRequest, bundleInvalid("invalid bundle: "+err.Error()))
		return req, domain.BundleImportPlan{}, false
	}
	body.Bundle = nil // the decoded bundle replaces the raw bytes
	// The access check ran on the streaming count; check the decoded bundle
	// too, so no key the scan and the decoder read differently can carry a
	// platform-wide (projectless) role, rule, skill or LOOP in.
	if req.Target.ProjectID == "" && bundleNonMCPAssets(req.Bundle) > 0 {
		bundleError(c, http.StatusBadRequest, bundleInvalid("target.projectId is required"))
		return req, domain.BundleImportPlan{}, false
	}
	if msg, _ := domain.BundleImportCheck(req.Bundle); msg != "" {
		bundleError(c, http.StatusBadRequest, bundleInvalid(msg))
		return req, domain.BundleImportPlan{}, false
	}
	if err := domain.VerifyBundle(req.Bundle); err != nil {
		h.respondBundleImportError(c, err)
		return req, domain.BundleImportPlan{}, false
	}
	verifyBundleMarketIDs(&req.Bundle)
	opts.MCPIDs = domain.BundleImportMCPIDs(req.Bundle, req.Decisions, opts.MCPScope, mcpOwnerKey(opts))
	opts.MCPIDAlternates = h.bundleMCPIDAlternates(req, opts)
	refs := domain.BundleImportCandidates(req.Bundle, req.Decisions)
	if len(refs) > domain.BundleImportMaxReferences {
		bundleError(c, http.StatusBadRequest, bundleInvalid(fmt.Sprintf("the bundle references more than %d assets", domain.BundleImportMaxReferences)))
		return req, domain.BundleImportPlan{}, false
	}
	state, err := h.repo.BundleTargetState(refs, opts)
	if err != nil {
		h.respondBundleImportError(c, err) // 500 bundle_import_failed
		return req, domain.BundleImportPlan{}, false
	}
	unshare := bundleUnshareGuard{h: h}
	for ref, asset := range state.Existing {
		asset.Writable = h.bundleAssetWritable(c, ref, asset)
		// Only an overwrite writes the target's sharing onto a stored asset.
		d, decided := req.Decisions[domain.BundleDecisionKey(ref)]
		if asset.Shared && !req.Target.Shared && decided && d.Action == domain.BundleActionOverwrite {
			id := asset.ID // the stored spelling of the ID
			if id == "" {
				id = ref.ID
			}
			blocker, err := unshare.blocker(ref.Type, id)
			if err != nil {
				h.respondBundleImportError(c, err)
				return req, domain.BundleImportPlan{}, false
			}
			asset.UnshareBlocker = blocker
		}
		state.Existing[ref] = asset
	}
	state.Invalid = map[domain.BundleItemRef]string{}
	lang := locale.Request(c.Request)
	for _, agent := range req.Bundle.Assets.Agents {
		if !bundleBuiltInOrDefaultExecutor(agent) {
			continue // a target executor; the planner checks that it exists
		}
		if err := validateCatalogAgentExecutorIn(&agent, lang); err != nil {
			state.Invalid[domain.BundleItemRef{Type: domain.BundleAssetAgent, ID: agent.ID}] = domain.BundleImportReason(lang.Message(err.Error()))
		}
	}
	if len(req.Bundle.Assets.Workflows) > 0 {
		h.bundleImportSandbox(c, req.Target, &state)
	}
	// The secret scan does not depend on the target: it runs once, even when
	// the plan is computed again below.
	warnings, err := domain.BundleImportWarnings(c.Request.Context(), req.Bundle)
	if err != nil {
		h.respondBundleImportError(c, err)
		return req, domain.BundleImportPlan{}, false
	}
	plan := domain.PlanBundleImportWithWarnings(req.Bundle, state, req.Decisions, req.Secrets, warnings)
	// The save checks that need the remapped definitions and the store run on
	// the planned writes; their failures re-plan as invalid items.
	invalid, err := h.bundleWriteChecks(c, plan.Writes, state)
	if err != nil {
		h.respondBundleImportError(c, err)
		return req, domain.BundleImportPlan{}, false
	}
	if len(invalid) > 0 {
		for ref, msg := range invalid {
			state.Invalid[ref] = msg
		}
		plan = domain.PlanBundleImportWithWarnings(req.Bundle, state, req.Decisions, req.Secrets, warnings)
	}
	sharer := h.bundleSharerName(c)
	for i := range plan.Writes.Workflows {
		if plan.Writes.Workflows[i].Def.Shared {
			// As a LOOP save: the store keeps the sharer of a LOOP that
			// is already shared and records this one for a new share.
			plan.Writes.Workflows[i].Def.Sharing = &domain.WorkflowSharing{By: sharer}
		}
		engine.NormalizeWorkflowRoutingEdgeIDs(&plan.Writes.Workflows[i].Def)
		// Stored as a LOOP save stores it: with the preview build node when
		// the preview is on. Errors were reported above.
		if attached, err := domain.AttachPreviewBuild(plan.Writes.Workflows[i].Def); err == nil {
			plan.Writes.Workflows[i].Def = attached
		}
	}
	for i := range plan.Writes.Agents {
		// Same normalization as a role save; errors were reported above.
		if bundleBuiltInOrDefaultExecutor(plan.Writes.Agents[i].Def) {
			_ = validateCatalogAgentExecutor(&plan.Writes.Agents[i].Def)
		}
	}
	// Bound the response: the plan is sent after the slots are released,
	// so its size, not a slot, is what an unread response holds.
	if n := bundleEncodedSize(plan); n > bundleImportMaxPlanResponse {
		bundleError(c, http.StatusRequestEntityTooLarge, &domain.BundleError{Code: domain.BundleErrLimitExceeded,
			Message: fmt.Sprintf("the import preview of this bundle would be %d bytes, more than the %d a preview may be; import fewer assets per bundle",
				n, bundleImportMaxPlanResponse)})
		return req, domain.BundleImportPlan{}, false
	}
	return req, plan, true
}

// bundleEncodedSize is the length of v encoded as a JSON response, counted
// without keeping the encoding.
func bundleEncodedSize(v any) int {
	var n byteCounter
	if err := json.NewEncoder(&n).Encode(v); err != nil {
		return 0
	}
	return int(n)
}

type byteCounter int

func (n *byteCounter) Write(p []byte) (int, error) {
	*n += byteCounter(len(p))
	return len(p), nil
}

// bundleSharerName is the name a LOOP save records as the sharer: the
// signed-in user's Chinese name, else the login name ("" without a user).
func (h *bundleHandlers) bundleSharerName(c *gin.Context) string {
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		return ""
	}
	if name := strings.TrimSpace(user.ChineseName); name != "" {
		return name
	}
	return user.LoginName
}

// bundleWriteChecks applies the checks of a LOOP save, a role save, a rule
// save and an MCP or skill save to the planned writes, as the target will see
// them after the import: LOOP definition, DAG, routing, failure routes,
// sandbox sharing, role scopes and the archive guard; role name, loop and
// hooks; the LOOP bindings of global rules.
func (h *bundleHandlers) bundleWriteChecks(c *gin.Context, w domain.BundleImportWrites, state domain.BundleTargetState) (map[domain.BundleItemRef]string, error) {
	invalid := map[domain.BundleItemRef]string{}
	agents := map[string]domain.AgentDefinition{}
	for _, a := range w.Agents {
		agents[a.Def.ID] = a.Def
		if err := repo.ValidateAgentDefinition(a.Def); err != nil {
			invalid[a.Ref] = domain.BundleImportReason(err.Error())
		}
	}
	// Sandboxes this import writes: a LOOP that points at one cannot be
	// checked against the store yet (the sandbox is written first, in the
	// same transaction, where the repo checks run again).
	pendingSandboxes := map[string]domain.SandboxProfile{}
	for _, sb := range w.Sandboxes {
		pendingSandboxes[strings.ToLower(sb.Def.ID)] = sb.Def
	}
	loops := map[string]bool{}
	planned := map[string]domain.WorkflowDefinition{}
	for _, wf := range w.Workflows {
		loops[wf.Def.ID] = true
		planned[wf.Def.ID] = wf.Def
	}
	// The archive guard of a LOOP save sees the LOOPs as they will be after
	// the import: the planned LOOPs replace the stored ones with their IDs.
	lang := locale.Request(c.Request)
	catalog := h.catalog
	var guard *workflowArchiveGuard
	afterImport := func() []domain.WorkflowDefinition {
		out := bundlePlannedWorkflows(w)
		for _, wf := range h.repo.Workflows() {
			if !loops[wf.ID] {
				out = append(out, wf)
			}
		}
		return out
	}
	// One runner check per import: its store lookups are cached across the
	// LOOPs, the steps of all LOOPs share one budget, and it stops when the
	// request ends.
	var runnerCheck *engine.RunnerBindingCheck
	// One routing check per import too: each role's artifact contracts are
	// indexed once for every step and LOOP that uses it.
	routingCheck := engine.NewRoutingArtifactCheck(h.repo, agents)
	if h.engine != nil {
		runnerCheck = h.engine.NewRunnerBindingCheck(c.Request.Context(), lang, agents, planned)
	}
	for _, item := range w.Workflows {
		// Stop between LOOPs once the client has gone: the remaining
		// checks would only be discarded.
		if err := c.Request.Context().Err(); err != nil {
			return nil, err
		}
		if err := h.bundleWorkflowCheck(item.Def, agents, routingCheck, pendingSandboxes, state.SandboxError == ""); err != nil {
			invalid[item.Ref] = domain.BundleImportReason(err.Error())
			continue
		}
		// The runner-binding check of a LOOP save, with the planned roles
		// and LOOPs in place of the stored ones: the steps of the run graph
		// must agree on one machine that offers their CLIs.
		if runnerCheck != nil && !item.Def.Generic && item.Def.Status != "archived" {
			if err := runnerCheck.Validate(item.Def); err != nil {
				if errors.Is(err, engine.ErrRunnerCheckBudget) {
					return nil, &domain.BundleError{Code: domain.BundleErrLimitExceeded, Message: lang.Text(
						fmt.Sprintf("此资产包的 LOOP 嵌套过多，执行机器绑定检查超过 %d 步；请分批导入 LOOP", engine.RunnerCheckMaxSteps),
						fmt.Sprintf("the LOOPs of this bundle nest too much: checking their machine bindings takes more than %d steps; import fewer LOOPs per bundle", engine.RunnerCheckMaxSteps))}
				}
				if ctxErr := c.Request.Context().Err(); ctxErr != nil {
					return nil, ctxErr
				}
				invalid[item.Ref] = domain.BundleImportReason(lang.Message(err.Error()))
				continue
			}
		}
		if item.Def.Status != "archived" {
			continue
		}
		if guard == nil {
			g := catalog.loadWorkflowArchiveGuard(afterImport())
			guard = &g
		}
		var reason string
		if item.Overwrite && item.Previous.Status != "archived" {
			// An overwrite must not archive a LOOP that projects, playbooks,
			// open requirements, triggers or (planned) LOOPs still use.
			r, err := guard.blocker(catalog, item.Def.ID, lang)
			if err != nil {
				return nil, err
			}
			reason = r
		} else {
			// Created or already archived: only an active LOOP of this import
			// may not start using it.
			reason = workflowNestedReferenceBlocker(bundlePlannedWorkflows(w), item.Def.ID, lang)
		}
		if reason != "" {
			invalid[item.Ref] = domain.BundleImportReason(reason)
		}
	}
	if len(w.Rules) > 0 {
		// One batched read of every bound LOOP, not a lookup per binding.
		var ids []string
		for _, item := range w.Rules {
			ids = append(ids, item.Def.WorkflowIDs...)
		}
		bound, err := h.repo.WorkflowsByIDs(ids)
		if err != nil {
			return nil, err
		}
		for _, item := range w.Rules {
			if err := repo.RuleWorkflowBindingsError(item.Def, loops, bound, item.Previous.WorkflowIDs); err != nil {
				invalid[item.Ref] = domain.BundleImportReason(err.Error())
			}
		}
	}
	for _, item := range w.MCPServers {
		if item.Def.ID == "" {
			continue // an undecided conflict: no row ID until skip, rename or overwrite
		}
		if err := repo.ValidateBundleMCPWrite(item); err != nil {
			invalid[item.Ref] = domain.BundleImportReason(err.Error())
		}
	}
	for _, item := range w.Skills {
		if err := repo.ValidateBundleFiles(item.Files, domain.SkillFileMaxBytes); err != nil {
			invalid[item.Ref] = domain.BundleImportReason(err.Error())
		}
	}
	return invalid, nil
}

// bundleNonMCPAssets counts the decoded definitions other than MCP servers.
func bundleNonMCPAssets(b domain.Bundle) int {
	a := b.Assets
	return len(a.Workflows) + len(a.Agents) + len(a.Rules) + len(a.Skills) + len(a.Sandboxes)
}

func bundlePlannedWorkflows(w domain.BundleImportWrites) []domain.WorkflowDefinition {
	out := make([]domain.WorkflowDefinition, 0, len(w.Workflows))
	for _, item := range w.Workflows {
		out = append(out, item.Def)
	}
	return out
}

func (h *bundleHandlers) bundleWorkflowCheck(def domain.WorkflowDefinition, agents map[string]domain.AgentDefinition, routing *engine.RoutingArtifactCheck, pendingSandboxes map[string]domain.SandboxProfile, sandboxChosen bool) error {
	def.Nodes = slices.Clone(def.Nodes)
	def.Edges = slices.Clone(def.Edges)
	// The preview checks of a LOOP save: a built-in CLI, and a contract
	// AttachPreviewBuild accepts (source path, index file, retention).
	if id := def.Preview.SelectedExecutorID(); def.Preview.Static() && id != "" {
		if _, supported := repo.BuiltInExecutor(id); !supported {
			return fmt.Errorf("the frontend preview uses an unsupported CLI: %s", id)
		}
	}
	if _, err := domain.AttachPreviewBuild(def); err != nil {
		return err
	}
	pending, bundled := domain.SandboxProfile{}, false
	if !def.AutoSelectSandbox && strings.TrimSpace(def.SandboxProfileID) != "" {
		pending, bundled = pendingSandboxes[strings.ToLower(strings.TrimSpace(def.SandboxProfileID))]
	}
	switch {
	case bundled:
		// The sandbox is imported with the LOOP: the LOOP save checks run
		// without the store lookup, and the sharing rule on the planned one.
		check := def
		check.AutoSelectSandbox, check.SandboxProfileID = true, ""
		if err := h.repo.ValidateWorkflowWrite(check, def.Status == "published"); err != nil {
			return err
		}
		if def.Shared && !pending.Shared {
			return fmt.Errorf("Shared LOOPs can only use shared sandboxes")
		}
	case sandboxChosen || strings.TrimSpace(def.SandboxProfileID) != "":
		if err := h.repo.ValidateWorkflowWrite(def, def.Status == "published"); err != nil {
			return err
		}
		if err := h.repo.ValidateWorkflowSharing(def); err != nil {
			return err
		}
	}
	engine.NormalizeWorkflowRoutingEdgeIDs(&def)
	if err := routing.Validate(def); err != nil {
		return err
	}
	if def.ID != engine.BaselineAlignWorkflowID {
		if err := domain.ValidateWorkflowRejectTargets(def); err != nil {
			return err
		}
	}
	// Roles written by the import belong to the target project; the stored
	// ones must be the project's own or shared, as on a LOOP save.
	stored := def
	stored.Nodes = stored.Nodes[:0:0]
	for _, node := range def.Nodes {
		if _, pending := agents[node.AgentID]; node.Type == "agent" && pending {
			continue
		}
		stored.Nodes = append(stored.Nodes, node)
	}
	return h.repo.ValidateWorkflowAgentScopes(stored)
}

// bundleBuiltInOrDefaultExecutor reports whether a role uses a built-in CLI
// (or none), whose model and effort rules a role save enforces.
func bundleBuiltInOrDefaultExecutor(agent domain.AgentDefinition) bool {
	id := strings.TrimSpace(agent.ExecutorID)
	if id == "" {
		return true
	}
	_, ok := repo.BuiltInExecutor(id)
	return ok
}

// bundleUnshareGuard reports why a shared target asset cannot be unshared,
// with the reference checks of a normal save: shared LOOPs using a role,
// shared roles using a rule or skill, shared LOOPs using a sandbox, and
// shared schedule tasks. It loads the shared roles, LOOPs and tasks once per
// import, on first use.
type bundleUnshareGuard struct {
	h         *bundleHandlers
	loaded    bool
	agents    []domain.AgentDefinition    // shared roles
	workflows []domain.WorkflowDefinition // shared, non-generic LOOPs
	// sandboxRefs holds the lower-cased fixed sandbox IDs of every shared
	// LOOP, generic ones included (as catalogHandlers.sharedWorkflowUsesSandbox).
	sandboxRefs map[string]bool
	tasks       []domain.SharedScheduleVersion
}

func (g *bundleUnshareGuard) load() error {
	if g.loaded {
		return nil
	}
	for _, agent := range g.h.repo.Agents() {
		if agent.Shared {
			g.agents = append(g.agents, agent)
		}
	}
	g.sandboxRefs = map[string]bool{}
	for _, wf := range g.h.repo.Workflows() {
		if !wf.Shared {
			continue
		}
		if ref := strings.TrimSpace(wf.SandboxProfileID); ref != "" && !wf.AutoSelectSandbox {
			g.sandboxRefs[strings.ToLower(ref)] = true
		}
		if !wf.Generic {
			g.workflows = append(g.workflows, wf)
		}
	}
	tasks, err := g.h.repo.SharedScheduleTasks()
	if err != nil {
		return err
	}
	g.tasks, g.loaded = tasks, true
	return nil
}

// blocker checks the stored asset id of type assetType ("" when it may be
// unshared).
func (g *bundleUnshareGuard) blocker(assetType, id string) (string, error) {
	var scheduleKind string
	switch assetType {
	case domain.BundleAssetAgent, domain.BundleAssetRule, domain.BundleAssetSkill, domain.BundleAssetWorkflow, domain.BundleAssetSandbox:
	default:
		return "", nil
	}
	if err := g.load(); err != nil {
		return "", err
	}
	switch assetType {
	case domain.BundleAssetSandbox:
		// As a sandbox save: a sandbox shared LOOPs still use stays shared.
		if g.sharedWorkflowUsesSandbox(id) {
			return "it is still used by a shared LOOP", nil
		}
		return "", nil
	case domain.BundleAssetAgent:
		if agent, ok := g.h.repo.Agent(id); ok && g.sharedWorkflowUsesAgent(agent) {
			return "it is still used by a shared LOOP", nil
		}
		scheduleKind = "agent"
	case domain.BundleAssetRule:
		if g.sharedAgentReferences("rule", id) {
			return "it is still used by a shared role", nil
		}
		return "", nil
	case domain.BundleAssetSkill:
		if g.sharedAgentReferences("skill", id) {
			return "it is still used by a shared role", nil
		}
		scheduleKind = "skill"
	case domain.BundleAssetWorkflow:
		scheduleKind = "sop"
	}
	for _, task := range g.tasks {
		if task.HasAsset(scheduleKind, id) {
			return "it is still used by a shared task", nil
		}
	}
	return "", nil
}

// sharedWorkflowUsesAgent is catalogHandlers.sharedWorkflowUsesAgent on the
// loaded LOOPs.
func (g *bundleUnshareGuard) sharedWorkflowUsesAgent(agent domain.AgentDefinition) bool {
	for _, workflow := range g.workflows {
		uses := slices.ContainsFunc(workflow.Nodes, func(node domain.WorkflowNode) bool {
			return node.Type == "agent" && strings.TrimSpace(node.AgentID) == agent.ID
		})
		if uses && !g.h.repo.AgentShadowsTemplateOutside(agent, workflow.ProjectID) {
			return true
		}
	}
	return false
}

// sharedWorkflowUsesSandbox is catalogHandlers.sharedWorkflowUsesSandbox on
// the loaded LOOPs: the ID as given or as stored (case-insensitive).
func (g *bundleUnshareGuard) sharedWorkflowUsesSandbox(id string) bool {
	id = strings.TrimSpace(id)
	if g.sandboxRefs[strings.ToLower(id)] {
		return true
	}
	if profile, ok := g.h.repo.Sandbox(id); ok {
		if stored := strings.TrimSpace(profile.ID); stored != "" {
			return g.sandboxRefs[strings.ToLower(stored)]
		}
	}
	return false
}

// sharedAgentReferences is catalogHandlers.sharedAgentReferences on the
// loaded roles.
func (g *bundleUnshareGuard) sharedAgentReferences(kind, id string) bool {
	for _, agent := range g.agents {
		refs := agent.Rules
		if kind == "skill" {
			refs = agent.Skills
		}
		if slices.Contains(refs, id) {
			return true
		}
	}
	return false
}

// recordBundleAssetEdits records, as a role or rule save does, the asset
// history of each overwritten role whose prompt or rule whose content changed.
func (h *bundleHandlers) recordBundleAssetEdits(c *gin.Context, w domain.BundleImportWrites) {
	source, _ := catalogEditSource(c.Request.Context())
	const note = "Bundle import"
	var uid int64
	if user, ok := h.requestUser(c.Request, true); ok {
		uid = user.ID
	}
	for _, item := range w.Agents {
		if item.Overwrite && item.Previous.Prompt != item.Def.Prompt {
			_, _, _ = h.repo.RecordAssetEdit(domain.EvoAssetAgent, item.Def.ID, item.Previous.Prompt, item.Def.Prompt, source, note, uid)
		}
	}
	for _, item := range w.Rules {
		if item.Overwrite && item.Previous.Content != item.Def.Content {
			_, _, _ = h.repo.RecordAssetEdit(domain.EvoAssetRule, item.Def.ID, item.Previous.Content, item.Def.Content, source, note, uid)
		}
	}
}

// bundleImportBounds caps the request size in items from the streaming count
// of the raw bundle, before it is decoded and before any per-reference lookup.
func bundleImportBounds(shape domain.BundleShape, req domain.BundleImportRequest) string {
	if msg := shape.LimitError(); msg != "" {
		return msg
	}
	switch {
	case len(req.Decisions) > domain.BundleImportMaxEntries, len(req.Secrets) > domain.BundleImportMaxEntries:
		return fmt.Sprintf("decisions and secrets are limited to %d entries each", domain.BundleImportMaxEntries)
	}
	return domain.BundleRequestSizeError(req.Decisions, req.Secrets)
}

// bundleMCPIDAlternates lists, per install ID a new MCP server of the bundle
// can get, the alternates a market or custom install would try when that ID
// is taken elsewhere (the keyed alternates, then a random one), so an import
// does not fail on an ID another user or project holds.
func (h *bundleHandlers) bundleMCPIDAlternates(req domain.BundleImportRequest, opts repo.BundleTargetOptions) map[string][]string {
	owner := mcpOwnerKey(opts)
	key := h.mcpInstallIDKey()
	out := map[string][]string{}
	for id, base := range domain.BundleImportMCPBases(req.Bundle, req.Decisions, opts.MCPScope, owner) {
		candidates := mcpInstallIDCandidates(key, base, opts.MCPScope, owner)
		out[id] = append(candidates[1:], randomMCPInstallID(base, opts.MCPScope, owner))
	}
	return out
}

func mcpOwnerKey(opts repo.BundleTargetOptions) string {
	if opts.MCPScope == domain.BundleMCPScopePersonal {
		return bundleUserKey(opts.UserID)
	}
	return opts.ProjectID
}

func bundleUserKey(id int64) string { return strconv.FormatInt(id, 10) }

// importTarget validates the target scope and the caller's write access to
// it. A project target needs a project writer; the personal MCP scope needs a
// signed-in user and only applies to MCP servers.
func (h *bundleHandlers) importTarget(c *gin.Context, req *domain.BundleImportRequest, nonMCPAssets int) (repo.BundleTargetOptions, bool) {
	t := &req.Target
	t.ProjectID = strings.TrimSpace(t.ProjectID)
	t.MCPScope = strings.TrimSpace(t.MCPScope)
	if t.MCPScope == "" {
		t.MCPScope = domain.BundleMCPScopeProject
	}
	opts := repo.BundleTargetOptions{ProjectID: t.ProjectID, Shared: t.Shared, MCPScope: t.MCPScope, UserID: h.bundleCallerID(c)}
	switch t.MCPScope {
	case domain.BundleMCPScopeProject:
	case domain.BundleMCPScopePersonal:
		if opts.UserID <= 0 {
			bundleError(c, http.StatusBadRequest, bundleInvalid("target.mcpScope personal needs a signed-in user"))
			return opts, false
		}
	default:
		bundleError(c, http.StatusBadRequest, bundleInvalid("target.mcpScope must be project or personal"))
		return opts, false
	}
	onlyPersonalMCP := t.MCPScope == domain.BundleMCPScopePersonal && nonMCPAssets == 0
	if t.ProjectID == "" {
		if !onlyPersonalMCP {
			bundleError(c, http.StatusBadRequest, bundleInvalid("target.projectId is required"))
			return opts, false
		}
		return opts, true
	}
	if _, found := h.repo.Project(t.ProjectID); !found {
		bundleError(c, http.StatusNotFound, &domain.BundleError{Code: domain.BundleErrItemNotFound, Message: projectNotFoundMessage})
		return opts, false
	}
	if !h.bundleProjectWritable(c, t.ProjectID) {
		bundleError(c, http.StatusForbidden, &domain.BundleError{Code: domain.BundleErrForbidden,
			Message: "only project members, project owners or platform administrators can import into the project"})
		return opts, false
	}
	return opts, true
}

// bundleProjectWritable is requireProjectWriter without writing a response.
func (h *bundleHandlers) bundleProjectWritable(c *gin.Context, projectID string) bool {
	if !authRequired() || h.isPlatformAdmin(c.Request) {
		return true
	}
	user, ok := h.requestUser(c.Request, true)
	if !ok {
		return true
	}
	return h.projectWriterAllowed(c, projectID, user.ID)
}

// bundleAssetWritable reports whether the caller may overwrite an existing
// target asset: MCP servers through the MCP edit rule, platform-wide assets
// only by administrators, project assets by project writers.
func (h *bundleHandlers) bundleAssetWritable(c *gin.Context, ref domain.BundleItemRef, asset domain.BundleTargetAsset) bool {
	if ref.Type == domain.BundleAssetMCP {
		server, _ := asset.Definition.(domain.MCPServerDefinition)
		return h.mcpServerEditable(c, server)
	}
	if strings.TrimSpace(asset.ProjectID) == "" {
		return !authRequired() || h.isPlatformAdmin(c.Request)
	}
	if !h.bundleProjectWritable(c, asset.ProjectID) {
		return false
	}
	// An overwrite drops the LOOP's notifications (they are not exported):
	// like a LOOP save that removes them, it needs notification rights.
	if wf, ok := asset.Definition.(domain.WorkflowDefinition); ok && workflowHasNotifications(wf) &&
		h.catalog != nil && h.catalog.notifications != nil {
		if status, _ := h.catalog.notifications.accessDenied(c, asset.ProjectID, true); status != 0 {
			return false
		}
	}
	return true
}

// bundleImportSandbox sets the sandbox imported LOOPs use, with the LOOP
// clone rule: autoSelectSandbox, or a profile visible in the target project.
func (h *bundleHandlers) bundleImportSandbox(c *gin.Context, t domain.BundleImportTarget, state *domain.BundleTargetState) {
	lang := locale.Request(c.Request)
	state.KeepBundledSandbox = t.KeepBundledSandbox
	id, auto, chosen, ok := selectWorkflowSandbox(h.repo, t.ProjectID, t.SandboxProfileID, t.AutoSelectSandbox)
	switch {
	case !ok:
		chosenID := strings.TrimSpace(t.SandboxProfileID)
		state.SandboxUnavailable = true
		state.SandboxError = fmt.Sprintf(lang.Text("所选运行沙箱 %s 在目标项目中不可用", "sandbox profile %s is not available in the target project"), chosenID)
	case !chosen:
		state.SandboxError = lang.Text("请选择运行沙箱（target.sandboxProfileId）或自动选择（target.autoSelectSandbox）", "choose target.sandboxProfileId or target.autoSelectSandbox for the imported LOOPs")
	default:
		state.SandboxProfileID, state.AutoSelectSandbox = id, auto
	}
}

func bundleInvalid(msg string) *domain.BundleError {
	return &domain.BundleError{Code: domain.BundleErrInvalidRequest, Message: domain.BundleImportReason(msg)}
}

func (h *bundleHandlers) respondBundleImportError(c *gin.Context, err error) {
	var be *domain.BundleError
	if !errors.As(err, &be) {
		log.Printf("bundle import failed: %v", err)
		lang := locale.Request(c.Request)
		bundleError(c, http.StatusInternalServerError, &domain.BundleError{
			Code:    domain.BundleErrImportFailed,
			Message: lang.Text("服务器错误，无法导入资产包。未写入任何内容。", "Could not import the bundle because of a server error. Nothing was written."),
		})
		return
	}
	h.respondBundleError(c, be)
}

// verifyBundleMarketIDs keeps an MCP server's marketId only when the market
// catalog has that item and the server matches it (transport, URL, auth and
// credential kind). Otherwise the server is a custom one: it must not take the
// row ID of a market install with its own URL or command.
func verifyBundleMarketIDs(b *domain.Bundle) {
	servers := slices.Clone(b.Assets.MCPServers)
	for i, s := range servers {
		if strings.TrimSpace(s.MarketID) == "" {
			continue
		}
		item, ok := marketItem(s.MarketID)
		if !ok || strings.TrimSpace(s.Transport) != item.Transport || strings.TrimSpace(s.URL) != item.URL ||
			strings.TrimSpace(s.AuthType) != item.AuthType || strings.TrimSpace(s.CredentialKind) != item.CredentialKind ||
			strings.TrimSpace(s.Command) != "" {
			if strings.TrimSpace(s.Key) == "" {
				servers[i].Key = domain.MCPServerKey(s) // keep the key the market ID gave
			}
			servers[i].MarketID = ""
		}
	}
	b.Assets.MCPServers = servers
}
