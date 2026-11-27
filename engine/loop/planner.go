// planner.go: the planner wake. Every wake is a FRESH agentcore session
// (agents are ephemeral; the blackboard is eternal — docs/design
// 00-domainpack.md §1.1). The system prompt is the pack-declared planner
// prompt rendered via text/template plus a code-owned artifact tail; the
// wake user message carries the drained DoneEvents (event-carried state
// transfer — the delta is inlined, not re-scanned) and a prefetched
// graph_overview snapshot.
package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"text/template"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/compaction"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/graphtools"
	"github.com/artex-anything/artex-anything/pack"
)

// PackView and TaskView are the object views pack prompts use: prompts
// reference {{.Pack.Name}} / {{.Task.Goal}} etc., so both must render as
// objects, not plain strings (missingkey=error makes a wrong shape a hard
// render error).
type PackView struct {
	Name    string
	Version string
}

type TaskView struct {
	ID          int64
	Goal        string
	Description string
}

// promptData is the template data for pack prompts (missingkey=error).
type promptData struct {
	Now          string
	Task         TaskView
	Pack         PackView
	ArtifactsDir string
	Role         string
}

// infraError marks a session-construction failure (prompt render, tool
// wiring) — an engine bug or misconfiguration, not an LLM/API hiccup. The
// loop aborts the whole run with status failed instead of settling it as a
// normal stop.
type infraError struct{ err error }

func (e *infraError) Error() string { return e.err.Error() }
func (e *infraError) Unwrap() error { return e.err }

func infraWrap(err error) error { return &infraError{err: err} }

// isInfra reports whether err (or its chain) carries an infraError.
func isInfra(err error) bool {
	var ie *infraError
	return errors.As(err, &ie)
}

// defaultPlannerPrompt is the built-in fallback when the pack declares no
// planner prompt file. The pack prompt carries the domain doctrine; the wake
// structure (triggers → overview → instructions → stall floor) is code-owned
// and arrives as the user message.
//
// Prompt-cache stability: the defaults deliberately contain NO volatile data
// (the wall-clock time moved to the per-round user message — see
// plannerWakeMessage — so re-rendered system prompts stay byte-identical
// across wakes and LLM prompt caching works). {{.Now}} still works in
// pack-supplied prompts (promptData is unchanged).
const defaultPlannerPrompt = `你是 {{.Pack.Name}} 领域包下自主探索引擎的「规划者」。你被事件驱动地频繁唤醒；每次唤醒都是全新会话，全部状态都在探索图里，你只负责推进它。你是规划者、不是执行者：本轮产物只能是【派发意图(add_intent)】或【判定目标(prove_goal)】，绝不亲自把活干完。

任务目标：{{.Task.Goal}}

**决策流程**：
1. 本轮 user 输入带有：自上轮以来的完成事件（intent #N done: … → 结论）与 graph_overview 预取态势。先读完成事件，再对照态势。
2. 需要更多细节时按需调用只读工具（graph_overview / node_detail 等），不要凭空臆测图里已有的状态。
3. **派发**：目标未达成、且方向未被现有 open/running 意图覆盖时，用 add_intent 批量派发（一次调用、数组提交，不逐条刷屏）。依赖在跑 work 产出的下游步骤，等它完成后的下一次唤醒再派；串行链路分步派，本轮只派前置已满足的步骤。
4. **验收**：当目标的验收标准已被事实/发现可证时，调用 prove_goal 提交证据。含量化条件的目标，先核对态势中的实测指标——未达标禁止 prove_goal，改派意图补差。
5. **收尾**：一切方向已被覆盖或在跑、且目标暂不可证 → 直接回复 NOOP 结束本轮。
6. **硬底线**：当输入出现「探索已停摆/STALLED」时，本轮【必须】至少派发一个意图。`

const defaultWorkerPrompt = `你是 {{.Pack.Name}} 领域包的「执行者」（worker，角色键 {{.Role}}）。你每次只领到一条意图（single mandate）：把它完整执行到底，并把结果写回探索图。状态写回是唯一权威产出——没写进图里的工作等于没做过。

**执行规约**：
1. 围绕这条意图开展工作，不要发散到别的意图。
2. 边做边记录：每个有结论的观察用 record_fact 写回——一句话摘要 + 证据（命令、文件路径、退出码），证据必须真实可查。
3. 产出的实体用 insert_entities 落库；重大发现用 report_finding。
4. 干完（或确认走不通）就停：不再发起新意图、不空转等待；走不通时在最终回复里说清卡点。`

// artifactTailTmpl is the code-owned prompt tail appended to every role's
// rendered body.
const artifactTailTmpl = `## Artifact rule（中间产物规约）
一切体积较大的输出（命令日志、patch、测试输出、报告）写入 {{.ArtifactsDir}} 目录下的文件；写回探索图的 record_fact / finding 只保留一句话摘要与证据指针（文件路径、命令及其退出码），不要粘贴大段原文。`

// RoleFor finds a pack role by engine kind (planner|worker|main), falling
// back to the role key, then to a synthetic spec (defaults apply). Shared
// with the manager chat path (internal/manager), which resolves the main
// role the same way.
func RoleFor(p *pack.Pack, kind string) pack.RoleSpec {
	for _, r := range p.Roles {
		if r.Kind == kind {
			return r
		}
	}
	for _, r := range p.Roles {
		if r.Key == kind {
			return r
		}
	}
	return pack.RoleSpec{Key: kind, Kind: kind}
}

// renderPrompt renders a role's prompt: pack file (or built-in default) via
// text/template with missingkey=error, plus the code-owned artifact tail.
func (s *state) renderPrompt(role pack.RoleSpec, fallback string) (string, error) {
	data := promptData{
		Now: time.Now().Format("2006-01-02 15:04:05"),
		Task: TaskView{
			ID:          s.cfg.TaskID,
			Goal:        s.taskGoal,
			Description: s.taskDesc,
		},
		Pack: PackView{
			Name:    s.cfg.Pack.Name,
			Version: s.cfg.Pack.Version,
		},
		ArtifactsDir: s.artifactsDir,
		Role:         role.Key,
	}
	body := fallback
	if role.Prompt != "" {
		path := filepath.Join(s.cfg.PackDir, filepath.FromSlash(role.Prompt))
		b, err := os.ReadFile(path)
		switch {
		case err == nil:
			body = string(b)
		case errors.Is(err, fs.ErrNotExist):
			s.logf("prompt file %s missing; using built-in default for role %q (run pack validation to catch this)", path, role.Key)
		default:
			return "", infraWrap(fmt.Errorf("loop: reading prompt for role %s: %w", role.Key, err))
		}
	}
	rendered, err := renderTemplate(role.Key, body, data)
	if err != nil {
		return "", infraWrap(fmt.Errorf("loop: rendering prompt for role %s: %w", role.Key, err))
	}
	tail, err := renderTemplate("artifact-rule", artifactTailTmpl, data)
	if err != nil {
		return "", infraWrap(fmt.Errorf("loop: rendering artifact tail: %w", err))
	}
	return rendered + "\n\n---\n\n" + tail, nil
}

func renderTemplate(name, body string, data promptData) (string, error) {
	tpl, err := template.New(name).Option("missingkey=error").Parse(body)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// runSession prompts a session once and returns its terminal state.
// Harness tool_use / tool_result events are journalled through onTool when
// non-nil (see toolTracer).
func runSession(ctx context.Context, sess *agentcore.Session, input string, onTool func(harness.Event)) (*harness.Terminal, error) {
	var term *harness.Terminal
	var ferr error
	for ev, err := range sess.Prompt(ctx, input) {
		if err != nil {
			ferr = err
			break
		}
		switch ev.Kind {
		case harness.KindResult:
			term = ev.Terminal
		case harness.KindToolUse, harness.KindToolResult:
			if onTool != nil {
				onTool(ev)
			}
		}
	}
	if term == nil {
		if ferr != nil {
			return nil, ferr
		}
		return nil, errors.New("loop: session ended without a result event")
	}
	if ferr == nil {
		ferr = term.Err
	}
	return term, ferr
}

// settlementPrompt is the wrap-up instruction the norma harness injects as a
// user turn the moment a session hits its MaxTurns/MaxDuration budget
// (harness.Settlement): the run checkpoints everything it learned instead of
// ending abruptly, then still finishes with the budget's terminal reason
// (ReasonMaxTurns/ReasonTimeout — settleIntent maps both to `exhausted`, and
// facts/findings written during the wrap-up turns persist in the graph
// regardless of the terminal state).
//
// Seam note (empty-turn nudge): the harness SKIPS Stop hooks entirely while
// the wrap-up phase is active — it checks `settling` before invoking
// Hooks.Stop (norma harness/query.go) — so steerHooks' empty-turn nudge can
// never fight the settlement turn; no suppression flag is needed here.
const settlementPrompt = `BUDGET REACHED — WRAP-UP MODE. Your budget for this session is exhausted. STOP starting new work immediately: no new exploration, no new commands, no new intents.
Your ONLY job now is to write back everything learned so far so nothing is lost:
- Workers: record every conclusion reached so far via record_fact (one summary sentence + real evidence each), discovered entities via insert_entities, and confirmed high-value results via report_finding.
- Planner: commit the plan as it stands via set_goals/add_intent, and call prove_goal for any goal whose acceptance criteria are already satisfied by recorded facts.
Then reply with a short final message: what was accomplished, what is partial, and what blocked you. Do not recap the whole session.`

// sessionOptions builds the fresh-session base options shared by planner and
// workers (ModeDefault: a tool call is allowed when its permission
// self-check allows — pack cli/mcp tools route through the guard policy in
// their Spec, the norma built-ins arrive pre-wrapped by guardTools, and
// graph tools keep their own self-allow; fresh session per wake/mandate;
// compaction on for long sessions). Tools, deferred disclosure, and skills
// are folded in afterwards by assembleSession.
//
// Budgets: MaxTurns from the role spec, MaxDuration from the resolved
// tuning (Config.MaxIntentDuration, default 20m — planner sessions get the
// same clamp), and a Settlement wrap-up on either budget hit so a
// budget-terminated session checkpoints its findings (settlementPrompt).
func (s *state) sessionOptions(system string, maxTurns int) agentcore.Options {
	if maxTurns <= 0 {
		maxTurns = 30
	}
	return agentcore.Options{
		Provider:               s.cfg.Provider,
		SystemPrompt:           []string{system},
		PermissionMode:         permission.ModeDefault,
		MaxTurns:               maxTurns,
		MaxDuration:            s.tuning.maxIntentDuration,
		Settlement:             &harness.Settlement{Prompt: settlementPrompt},
		WorkingDir:             s.cfg.WorkDir,
		Compaction:             &compaction.Config{},
		DisableBackgroundTasks: true,
		OnWarn:                 func(msg string) { s.logf("%s", msg) },
	}
}

// runPlannerRound runs one planning round: fresh session, one prompt.
func (s *state) runPlannerRound(ctx context.Context, events []engine.DoneEvent, stalled bool) error {
	role := RoleFor(s.cfg.Pack, "planner")
	system, err := s.renderPrompt(role, defaultPlannerPrompt)
	if err != nil {
		return err
	}
	tools := s.gt.PlannerTools()
	if len(tools) == 0 {
		s.logf("warning: pack role %q binds no graph tools (graphtools binds strictly by role.Tools); the planner cannot touch the graph", role.Key)
	}
	opts := s.sessionOptions(system, role.MaxTurns)
	if err := s.assembleSession(ctx, role, tools, &opts); err != nil {
		return err
	}
	opts.Tools = append(opts.Tools, guardTools(tool.DefaultTools(), s.runPolicy())...)
	// Supervision (only with a live Control handle; nil must mean an
	// unchanged session): steer_work / kill_work over running intents, plus
	// the prompt block that tells the planner how to use them. The block is
	// APPENDED as a new prompt segment — rebuilding the segment slice would
	// drop the assembled deferred-tools block and invalidate the
	// DynamicBoundary index assembly set.
	if sup := claimSupervisionTools(opts.Tools, NewSupervisionTools(s.cfg.Control, s.store, s.cfg.TaskID), func(f string, a ...any) { s.warnTask(fmt.Sprintf(f, a...)) }); len(sup) > 0 {
		opts.Tools = append(opts.Tools, sup...)
		opts.SystemPrompt = append(opts.SystemPrompt, supervisionPromptBlock)
	}
	sess := agentcore.NewSession(opts)
	defer sess.Close()

	// Goal hard floor: a graph with zero goal nodes means the planner has
	// not yet turned the task into verifiable acceptance criteria — without
	// goals the run can never settle as goal_met, only as a goalless stop.
	noGoals := false
	if nodes, err := s.store.ListByKind(ctx, s.cfg.TaskID, "goal", 1); err == nil && len(nodes) == 0 {
		noGoals = true
	}

	// Tag the session context with the planner role (usage attribution) and
	// journal the session's tool traffic.
	ctx = WithRole(ctx, "planner")
	term, err := runSession(ctx, sess, s.plannerWakeMessage(ctx, events, stalled, noGoals),
		(&toolTracer{s: s, ctx: ctx, worker: "planner"}).event)
	if err != nil {
		return err
	}
	if text := firstLine(term.Text); text == "NOOP" {
		s.logf("planner round: NOOP")
	}
	return nil
}

// plannerWakeMessage builds the single user message of the round: drained
// DoneEvents (event-carried state transfer), a prefetched graph_overview
// snapshot, the round instructions, and the stall hard floor.
func (s *state) plannerWakeMessage(ctx context.Context, events []engine.DoneEvent, stalled, noGoals bool) string {
	var b bytes.Buffer
	if s.taskGoal != "" {
		fmt.Fprintf(&b, "任务目标：%s\n\n", s.taskGoal)
	}
	// The pool the planner schedules for: total slots and how many are
	// currently mid-intent (a full pool means dispatched intents queue).
	fmt.Fprintf(&b, "Worker pool: %d workers (%d busy)\n\n", s.tuning.workers, s.workers.busyCount())
	if noGoals {
		b.WriteString("⚠️ 图中尚无任何 goal 节点。本轮【必须】先调用 set_goals，把任务目标拆解为可验收的目标（每条含 criteria，必要时含 quant），然后再派发意图。没有 goal 的探索无法被验证，也不允许直接派发意图。\n\n")
	}
	if len(events) == 0 {
		b.WriteString("【本轮触发】任务启动/心跳唤醒：尚无新的完成事件。若图中还没有目标与意图，先用 set_goals 建立可验收目标，再用 add_intent 派发开局意图。\n")
	} else {
		b.WriteString("【本轮触发：自上轮以来的完成事件（先看这里）】\n")
		for _, ev := range events {
			mark := "done"
			if ev.IsError {
				mark = "failed/blocked"
			}
			// Authority demotion: the conclusion is worker-authored text —
			// possibly poisoned by whatever the worker read. It reaches the
			// planner only inside the labeled, quoted untrusted block.
			if demoted := graphtools.DemoteWorkerOutput(ev.Conclusion); demoted != "" {
				fmt.Fprintf(&b, "- intent #%d %s: %s →\n%s\n", ev.IntentID, mark, ev.IntentSummary, demoted)
			} else {
				fmt.Fprintf(&b, "- intent #%d %s: %s → (no conclusion text)\n", ev.IntentID, mark, ev.IntentSummary)
			}
		}
		b.WriteString("（细节可用 node_detail 等工具再查。）\n")
	}
	if ov, err := s.gt.OverviewJSON(ctx); err == nil {
		if j, merr := json.Marshal(ov); merr == nil {
			fmt.Fprintf(&b, "\n【本轮态势（graph_overview 预取，等同你调用该工具的返回）】\n%s\n", j)
		}
	} else {
		b.WriteString("\n态势预取失败：请先调用 graph_overview 了解当前图状态。\n")
	}
	for _, f := range s.takeFindings() {
		fmt.Fprintf(&b, "\nFINDING (mid-flight from intent #%d): %s\n", f.intentID, f.summary)
	}
	for _, hint := range s.takeHints() {
		fmt.Fprintf(&b, "\nHUMAN HINT: %s\n", hint)
	}
	b.WriteString(`
【本轮指令】
1. 需要细节时按需调 graph_overview / node_detail 等工具。
2. 对已解除阻塞、未被覆盖的下一步，用 add_intent 派发意图（一次批量调用）。
3. 当目标验收标准已被事实可证时，调用 prove_goal。
4. 无事可做（一切已被覆盖或在跑）时回复 NOOP。
`)
	if stalled {
		b.WriteString("\n⚠️ 探索已停摆/STALLED: you MUST emit at least one intent this round (add_intent).\n")
	}
	// Wall-clock time lives in the per-round user message (moved out of the
	// default system prompts so they stay byte-identical across wakes and
	// LLM prompt caching works).
	fmt.Fprintf(&b, "\nCurrent time: %s\n", time.Now().Format("2006-01-02 15:04:05"))
	return b.String()
}
