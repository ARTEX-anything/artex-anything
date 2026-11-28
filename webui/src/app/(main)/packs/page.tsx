"use client";

import * as React from "react";

import {
  CircleHelpIcon,
  FolderCheckIcon,
  HistoryIcon,
  PackageIcon,
  PlayIcon,
  RefreshCwIcon,
  TerminalIcon,
} from "lucide-react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { fmtRel, fmtTime } from "@/components/function/format";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import { normalizeJobQuestions, pendingJobQuestions, settledJobQuestions } from "@/lib/job-questions";
import type { Job, JobQuestion, JobStatus, PackInfo } from "@/lib/types";

// Packs — the installed pack list (GET /api/packs?validate=1, validation is
// on-demand server-side) plus the three pack-build job launchers:
//   wizard    — paste a survey answers YAML → generates a pack
//   interview — describe the domain → LLM surveyor → wizard path
//   verify    — structural (L0) / provers-build (L1) gate over a pack
// The interview is INTERACTIVE: the surveyor may pause the job on a pending
// question (job.questions, POST /api/jobs/{id}/answers to answer) — the job
// row renders an inline composer until it is answered.
// Job state lives on the server: the "Recent generation jobs" section polls
// GET /api/jobs (3s while any job is pending/running, 15s otherwise) and is
// restored on page load — a refresh keeps past jobs and their generated packs
// visible (generated packs land in PacksDir, so GET /api/packs shows them too;
// the packs table re-fetches when a generation job completes).

const JOB_POLL_MS = 3000;
const IDLE_POLL_MS = 15000;

const JOB_TONE: Record<JobStatus, string> = {
  pending: "border-amber-500/20 bg-amber-500/15 text-amber-600 dark:text-amber-400",
  running: "border-blue-500/20 bg-blue-500/15 text-blue-600 dark:text-blue-400",
  done: "border-emerald-500/20 bg-emerald-500/15 text-emerald-600 dark:text-emerald-400",
  failed: "border-red-500/20 bg-red-500/15 text-red-600 dark:text-red-400",
};

function StatusBadgeFor({ status }: { status: JobStatus }) {
  const t = useTranslations("packs.job");
  // The status vocabulary is a closed union; t.has keeps a lagging server's
  // older labels from rendering as a missing-key warning.
  const key = `status.${status}`;
  return (
    <Badge variant="outline" className={JOB_TONE[status]}>
      {t.has(key) ? t(key) : status}
    </Badge>
  );
}

// answersPackName peeks at the survey YAML's domain.name so the UI can tell
// when the target pack already exists (→ overwrite switch). Indented `name:`
// only — top-level manifest keys never collide with domain fields. The server
// stays the authority; this only drives the checkbox.
function answersPackName(yaml: string): string | null {
  const m = yaml.match(/^[ \t]+name:[ \t]*["']?([^"'\n#]+?)["']?[ \t]*$/m);
  const name = m?.[1]?.trim();
  return name || null;
}

// resultText summarizes a settled job for its row: the failure reason, the
// verify verdict, or (wizard/interview) the generated pack identity + path.
function JobSummary({ job }: { job: Job }) {
  const t = useTranslations("packs.history");
  if (job.status === "failed" && job.error) {
    const providerIssue = job.error.includes("building provider");
    return (
      <span className="max-w-md truncate text-destructive text-xs" title={job.error}>
        {job.error}
        {providerIssue && <span className="ml-1 text-muted-foreground"> — {t("providerHint")}</span>}
      </span>
    );
  }
  if (job.status === "done" && job.result && typeof job.result === "object") {
    const r = job.result as Record<string, unknown>;
    if (job.kind === "verify") {
      const pass = r.pass === true;
      const level = typeof r.level_reached === "number" ? r.level_reached : 0;
      const problems = Array.isArray(r.problems) ? r.problems.length : 0;
      return (
        <Badge variant="outline" className={pass ? JOB_TONE.done : JOB_TONE.failed}>
          {pass ? t("verifyPassed", { level }) : t("verifyFailed", { count: problems })}
        </Badge>
      );
    }
  }
  return null;
}

// GeneratedPackHint marks a settled wizard/interview row with the pack it
// wrote into PacksDir — the same entry the refreshed packs table above shows.
function GeneratedPackHint({ job }: { job: Job }) {
  const t = useTranslations("packs.history");
  const isGeneration = job.kind === "wizard" || job.kind === "interview";
  if (job.status !== "done" || !isGeneration || !job.result || typeof job.result !== "object") return null;
  const r = job.result as Record<string, unknown>;
  // packName/packDir are canonical (older servers send pack/dir aliases).
  const packName = typeof r.packName === "string" ? r.packName : r.pack;
  const packDir = typeof r.packDir === "string" ? r.packDir : r.dir;
  if (typeof packName !== "string" || typeof packDir !== "string") return null;
  return (
    <span className="flex items-center gap-1.5 text-xs">
      <FolderCheckIcon className="size-3.5 shrink-0 text-emerald-500" />
      <code className="rounded bg-muted px-1.5 py-0.5 font-mono" title={packDir}>
        {packName}
      </code>
      <span className="text-muted-foreground">{t("inPacksHint")}</span>
    </span>
  );
}

// QuestionComposer answers one pending interview question inline: question
// text prominent, the surveyor's why muted, a one-line input + submit. A
// submit POSTs /api/jobs/{id}/answers and refreshes the job list; while the
// question stays pending the pulsing badge marks the interview as BLOCKED on
// the surveyor's side (the job cannot proceed until this is answered).
function QuestionComposer({
  job,
  question,
  onAnswered,
}: {
  job: Job;
  question: JobQuestion;
  onAnswered: (jobId: string) => void;
}) {
  const t = useTranslations("packs.questions");
  const [text, setText] = React.useState("");
  const [busy, setBusy] = React.useState(false);

  async function submit() {
    const answer = text.trim();
    if (!answer || busy) return;
    setBusy(true);
    try {
      await api.jobAnswer(job.id, { index: question.index, answer });
      toast.success(t("sentToast"));
      onAnswered(job.id);
    } catch (e) {
      // A 409 (already answered) lands here too — the refresh below the catch
      // is skipped, but the next poll flips the row to its answered state.
      toast.error(`${t("failed")}: ${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="rounded-md border border-blue-500/40 bg-blue-500/5 p-3">
      <div className="flex flex-wrap items-start gap-2">
        <div className="min-w-0 flex-1">
          <p className="font-medium text-sm">{question.question}</p>
          {question.why && <p className="mt-0.5 text-muted-foreground text-xs">{question.why}</p>}
        </div>
        <span className="flex shrink-0 items-center gap-1.5 text-blue-600 text-xs dark:text-blue-400">
          <span className="size-2 animate-pulse rounded-full bg-blue-500" aria-hidden />
          {t("waiting")}
        </span>
      </div>
      <div className="mt-2 flex gap-2">
        <Input
          value={text}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              void submit();
            }
          }}
          placeholder={t("answerPlaceholder")}
          disabled={busy}
          aria-label={question.question}
        />
        <Button size="sm" variant="outline" disabled={busy || !text.trim()} onClick={() => void submit()}>
          {busy ? t("sending") : t("submit")}
        </Button>
      </div>
    </div>
  );
}

// AnsweredQuestionLine collapses a settled question to a one-line Q→A in the
// job's history area (abstained renders its own label instead of an answer).
function AnsweredQuestionLine({ question }: { question: JobQuestion }) {
  const t = useTranslations("packs.questions");
  return (
    <div className="flex items-baseline gap-2 text-xs">
      <CircleHelpIcon className="size-3.5 shrink-0 translate-y-0.5 text-muted-foreground" />
      <span className="min-w-0 flex-1 truncate" title={question.question}>
        {question.question}
      </span>
      <span className="shrink-0 text-muted-foreground">→</span>
      <span className="min-w-0 flex-1 truncate text-muted-foreground" title={question.answer}>
        {question.status === "abstained" || !question.answer ? t("abstained") : question.answer}
      </span>
    </div>
  );
}

// JobQuestions is the packs-page surface for the INTERACTIVE interview: while
// the surveyor waits on an answer, each pending question renders as a
// composer (the row stays visually "live"); settled questions collapse to
// one-line Q→A entries underneath. Renders nothing for non-interview rows.
function JobQuestions({ job, onAnswered }: { job: Job; onAnswered: (jobId: string) => void }) {
  const t = useTranslations("packs.questions");
  const questions = normalizeJobQuestions(job.questions);
  if (questions.length === 0) return null;
  const pending = pendingJobQuestions(questions);
  const settled = settledJobQuestions(questions);
  if (pending.length === 0 && settled.length === 0) return null;
  return (
    <div className="mt-2 flex flex-col gap-2">
      {pending.length > 0 && (
        <div className="flex items-center gap-1.5 text-blue-600 text-xs dark:text-blue-400">
          <span className="size-2 animate-pulse rounded-full bg-blue-500" aria-hidden />
          {t("sectionTitle")}
          <span className="text-muted-foreground">· {t("blockedHint")}</span>
        </div>
      )}
      {pending.map((q) => (
        <QuestionComposer key={q.index} job={job} question={q} onAnswered={onAnswered} />
      ))}
      {settled.map((q) => (
        <AnsweredQuestionLine key={q.index} question={q} />
      ))}
    </div>
  );
}

// JobRow renders one job of the server-side history: kind + status badges,
// created time, an error/result summary, the generated-pack hint, the
// interactive interview question surface (pending = composer, settled = Q→A
// one-liner), and an expandable terminal-style log tail. `openJobId`
// (single-open accordion) also drives the scroll-into-view after a launch.
function JobRow({
  job,
  open,
  onToggle,
  onAnswered,
}: {
  job: Job;
  open: boolean;
  onToggle: (id: string) => void;
  onAnswered: (id: string) => void;
}) {
  const t = useTranslations("packs.history");
  const created = new Date(job.created_at);
  return (
    <div
      id={`job-row-${job.id}`}
      className={open ? "rounded-md border border-primary/40 bg-muted/30 p-3" : "rounded-md border p-3"}
    >
      <div className="flex flex-wrap items-center gap-2">
        <Badge variant="outline" className="text-muted-foreground">
          {job.kind}
        </Badge>
        <StatusBadgeFor status={job.status} />
        <span
          className="text-muted-foreground text-xs tabular-nums"
          title={Number.isNaN(created.getTime()) ? job.created_at : created.toLocaleString()}
        >
          {fmtTime(job.created_at)} · {fmtRel(job.created_at)}
        </span>
        <JobSummary job={job} />
        <div className="ml-auto flex items-center gap-2">
          <GeneratedPackHint job={job} />
          <Button size="sm" variant="ghost" aria-expanded={open} onClick={() => onToggle(job.id)}>
            <TerminalIcon />
            {t("log")}
          </Button>
        </div>
      </div>
      <JobQuestions job={job} onAnswered={onAnswered} />
      {open && (
        <pre className="mt-2 max-h-56 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-3 font-mono text-[11px] leading-relaxed">
          {job.log.length > 0 ? job.log.join("\n") : t("noLog")}
        </pre>
      )}
    </div>
  );
}

function WizardLauncher({ packs, onLaunched }: { packs: PackInfo[]; onLaunched: (id: string) => void }) {
  const t = useTranslations("packs.wizard");
  const [answersYaml, setAnswersYaml] = React.useState("");
  const [overwrite, setOverwrite] = React.useState(false);
  const [busy, setBusy] = React.useState(false);

  const targetName = React.useMemo(() => answersPackName(answersYaml), [answersYaml]);
  const targetExists = !!targetName && packs.some((p) => (p.name || p.dir) === targetName);

  async function launch() {
    setBusy(true);
    try {
      // wizard params are {"answers": <survey YAML string>} (+ overwrite when
      // the target pack already exists in PacksDir) — the server generates the
      // pack under PacksDir/<domain.name> itself (no out_dir).
      const params: Record<string, unknown> = { answers: answersYaml };
      if (targetExists && overwrite) params.overwrite = true;
      const created = await api.jobCreate({ kind: "wizard", params });
      toast.success(t("launched", { id: created.id }));
      setAnswersYaml("");
      setOverwrite(false);
      onLaunched(created.id);
    } catch (e) {
      toast.error(`${t("failed")}: ${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-sm">{t("title")}</CardTitle>
        <p className="text-muted-foreground text-xs">{t("description")}</p>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <div className="flex flex-col gap-1.5">
          <Label htmlFor="wizard-answers">{t("answers")}</Label>
          <Textarea
            id="wizard-answers"
            rows={6}
            value={answersYaml}
            onChange={(e) => setAnswersYaml(e.target.value)}
            placeholder={t("answersPlaceholder")}
            className="font-mono text-xs"
          />
        </div>
        {targetExists && (
          <Label className="flex items-center gap-2 font-normal text-xs">
            <Checkbox
              checked={overwrite}
              onCheckedChange={(v) => setOverwrite(v === true)}
              aria-label={t("overwrite")}
            />
            {t("overwrite")}
          </Label>
        )}
        <Button size="sm" onClick={() => void launch()} disabled={busy || !answersYaml.trim()}>
          <PlayIcon />
          {t("launch")}
        </Button>
      </CardContent>
    </Card>
  );
}

function InterviewLauncher({ onLaunched }: { onLaunched: (id: string) => void }) {
  const t = useTranslations("packs.interview");
  const [description, setDescription] = React.useState("");
  const [busy, setBusy] = React.useState(false);

  async function launch() {
    setBusy(true);
    try {
      // interview params are {"description"} (maxQuestions optional) — the
      // target pack name only settles after the LLM surveyor runs, so there is
      // no pre-launch overwrite switch here (a regeneration collision surfaces
      // as a job error instead).
      const created = await api.jobCreate({ kind: "interview", params: { description } });
      toast.success(t("launched", { id: created.id }));
      setDescription("");
      onLaunched(created.id);
    } catch (e) {
      toast.error(`${t("failed")}: ${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-sm">{t("title")}</CardTitle>
        <p className="text-muted-foreground text-xs">{t("description")}</p>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <div className="flex flex-col gap-1.5">
          <Label htmlFor="interview-description">{t("descriptionField")}</Label>
          <Textarea
            id="interview-description"
            rows={3}
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            placeholder={t("placeholder")}
          />
        </div>
        <Button size="sm" onClick={() => void launch()} disabled={busy || !description.trim()}>
          <PlayIcon />
          {t("launch")}
        </Button>
      </CardContent>
    </Card>
  );
}

function VerifyLauncher({ packs, onLaunched }: { packs: PackInfo[]; onLaunched: (id: string) => void }) {
  const t = useTranslations("packs.verify");
  const [pack, setPack] = React.useState("");
  const [level, setLevel] = React.useState("1");
  const [busy, setBusy] = React.useState(false);

  // The verify job resolves its target under PacksDir by pack identity
  // (`name`, the pack.yaml field — dir fallback for an entry without one).
  React.useEffect(() => {
    setPack((cur) => cur || packs[0]?.name || packs[0]?.dir || "");
  }, [packs]);

  async function launch() {
    setBusy(true);
    try {
      // verify params are {"pack","level"} — the pack must live in PacksDir;
      // there is no workdir override on the job.
      const created = await api.jobCreate({ kind: "verify", params: { pack, level: Number(level) } });
      toast.success(t("launched", { id: created.id }));
      onLaunched(created.id);
    } catch (e) {
      toast.error(`${t("failed")}: ${(e as Error).message}`);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-sm">{t("title")}</CardTitle>
        <p className="text-muted-foreground text-xs">{t("description")}</p>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div className="flex flex-col gap-1.5">
            <Label>{t("pack")}</Label>
            <Select value={pack} onValueChange={setPack}>
              <SelectTrigger className="w-full">
                <SelectValue placeholder="—" />
              </SelectTrigger>
              <SelectContent>
                {packs.map((p) => (
                  <SelectItem key={p.dir} value={p.name || p.dir}>
                    {p.name || p.dir}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label>{t("level")}</Label>
            <Select value={level} onValueChange={setLevel}>
              <SelectTrigger className="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="0">L0 · {t("level0")}</SelectItem>
                <SelectItem value="1">L1 · {t("level1")}</SelectItem>
              </SelectContent>
            </Select>
          </div>
        </div>
        <Button size="sm" onClick={() => void launch()} disabled={busy || !pack}>
          <PlayIcon />
          {t("launch")}
        </Button>
      </CardContent>
    </Card>
  );
}

// validationCell renders the on-demand validation badge (+ problems) for one
// pack row; `valid` is absent unless ?validate=1 was served.
export function ValidationCell({ pack }: { pack: PackInfo }) {
  const t = useTranslations("packs");
  if (pack.valid === undefined) {
    return (
      <Badge variant="outline" className="text-muted-foreground">
        {t("notValidated")}
      </Badge>
    );
  }
  if (pack.valid) {
    return (
      <Badge className="border-emerald-500/20 bg-emerald-500/15 text-emerald-600 dark:text-emerald-400">
        {t("valid")}
      </Badge>
    );
  }
  return (
    <div className="flex flex-col gap-1">
      <Badge variant="outline" className="border-red-500/20 bg-red-500/15 text-red-600 dark:text-red-400">
        {t("invalid")}
      </Badge>
      {(pack.problems ?? []).map((problem) => (
        <span key={problem} className="text-[10px] text-red-600 dark:text-red-400">
          {problem}
        </span>
      ))}
    </div>
  );
}

export default function PacksPage() {
  const t = useTranslations("packs");
  const [packs, setPacks] = React.useState<PackInfo[] | null>(null);
  const [error, setError] = React.useState<string | null>(null);
  const [jobs, setJobs] = React.useState<Job[] | null>(null);
  // Single-open accordion over the history rows; set on launch so the new job
  // row expands and scrolls into view as soon as the list serves it.
  const [openJobId, setOpenJobId] = React.useState<string | null>(null);

  const load = React.useCallback(async () => {
    try {
      const r = await api.packs(true);
      setPacks(r.packs);
      setError(null);
    } catch (e) {
      setError((e as Error).message);
    }
  }, []);

  // Toast labels ride a ref so the jobs poll callback stays identity-stable
  // across renders (the poll interval must not reset on every keystroke).
  const toastLabels = React.useRef({ done: "", failed: "" });
  toastLabels.current = { done: t("job.doneToast"), failed: t("job.failedToast") };

  // Last observed status per job id — null until the first fetch lands, so
  // history restored on page load never replays toasts for old completions.
  const prevStatuses = React.useRef<Map<string, JobStatus> | null>(null);

  const loadJobs = React.useCallback(async () => {
    let fetched: Job[];
    try {
      fetched = (await api.jobsList()).jobs;
    } catch {
      return; // transient poll failure — the interval retries
    }
    setJobs(fetched);
    const prev = prevStatuses.current;
    if (prev) {
      for (const j of fetched) {
        const before = prev.get(j.id);
        const settled = j.status === "done" || j.status === "failed";
        if ((before === "pending" || before === "running") && settled) {
          if (j.status === "failed") {
            toast.error(`${toastLabels.current.failed}: ${j.error ?? "—"}`);
          } else {
            toast.success(toastLabels.current.done);
            // Generation jobs write into PacksDir — surface the new pack.
            if (j.kind === "wizard" || j.kind === "interview") void load();
          }
        }
      }
    }
    prevStatuses.current = new Map(fetched.map((j) => [j.id, j.status]));
  }, [load]);

  const anyActive = jobs?.some((j) => j.status === "pending" || j.status === "running") ?? false;

  React.useEffect(() => {
    void loadJobs();
    const timer = setInterval(() => void loadJobs(), anyActive ? JOB_POLL_MS : IDLE_POLL_MS);
    return () => clearInterval(timer);
  }, [loadJobs, anyActive]);

  React.useEffect(() => {
    void load();
  }, [load]);

  // Scroll the launched job's row into view once the list carries it.
  const scrolledFor = React.useRef<string | null>(null);
  React.useEffect(() => {
    if (!openJobId || scrolledFor.current === openJobId) return;
    if (!jobs?.some((j) => j.id === openJobId)) return;
    scrolledFor.current = openJobId;
    document.getElementById(`job-row-${openJobId}`)?.scrollIntoView({ behavior: "smooth", block: "center" });
  }, [openJobId, jobs]);

  function toggleJob(id: string) {
    setOpenJobId((cur) => (cur === id ? null : id));
  }

  function onLaunched(id: string) {
    setOpenJobId(id);
    void loadJobs();
  }

  // After an interview answer is accepted, re-poll immediately so the row
  // flips pending → answered without waiting for the next tick (a blocked
  // interview keeps the job "running", so anyActive below stays true and the
  // existing 3s poll keeps the question surface fresh — no SSE needed).
  function onQuestionAnswered(_id: string) {
    void loadJobs();
  }

  // List body: loading → empty → pack table (statements, not nested ternaries).
  let listBody: React.ReactNode;
  const packList = packs ?? [];
  if (packs === null && !error) {
    listBody = <p className="p-4 text-muted-foreground text-sm">{t("loading")}</p>;
  } else if (packList.length === 0) {
    listBody = (
      <div className="flex flex-col items-center gap-2 p-10 text-center">
        <PackageIcon className="size-8 text-muted-foreground/50" />
        <p className="text-muted-foreground text-sm">{t("empty")}</p>
      </div>
    );
  } else {
    listBody = (
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>{t("colName")}</TableHead>
            <TableHead className="w-20">{t("colVersion")}</TableHead>
            <TableHead>{t("colDescription")}</TableHead>
            <TableHead className="w-56">{t("colValidation")}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {(packs ?? []).map((p) => (
            <TableRow key={p.dir}>
              <TableCell>
                <code
                  className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs"
                  title={p.dir !== p.name ? `${p.name} · ${t("dirLabel")} ${p.dir}` : p.dir}
                >
                  {p.name || p.dir}
                </code>
              </TableCell>
              <TableCell className="tabular-nums">{p.version || "—"}</TableCell>
              <TableCell className="max-w-md">
                <span className="line-clamp-2 text-muted-foreground text-xs" title={p.description}>
                  {p.description || "—"}
                  {p.keywords && p.keywords.length > 0 && (
                    <span className="ml-2 text-[10px] text-muted-foreground/70">{p.keywords.join(", ")}</span>
                  )}
                </span>
              </TableCell>
              <TableCell>
                <ValidationCell pack={p} />
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    );
  }

  // History body: loading → empty → job rows (newest first, server-ordered).
  let historyBody: React.ReactNode;
  const jobList = jobs ?? [];
  if (jobs === null) {
    historyBody = <p className="text-muted-foreground text-sm">{t("loading")}</p>;
  } else if (jobList.length === 0) {
    historyBody = <p className="text-muted-foreground text-sm">{t("history.empty")}</p>;
  } else {
    historyBody = jobList.map((j) => (
      <JobRow key={j.id} job={j} open={j.id === openJobId} onToggle={toggleJob} onAnswered={onQuestionAnswered} />
    ));
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h1 className="font-semibold text-lg tracking-tight">{t("title")}</h1>
          <p className="text-muted-foreground text-xs">{t("subtitle")}</p>
        </div>
        <Button variant="outline" size="sm" onClick={() => void load()}>
          <RefreshCwIcon />
          {t("refresh")}
        </Button>
      </div>

      {error && <Card className="border-destructive/40 p-4 text-destructive text-xs">{error}</Card>}

      <Card className="overflow-hidden p-0">{listBody}</Card>

      <div className="grid grid-cols-1 gap-3 xl:grid-cols-3">
        <WizardLauncher packs={packs ?? []} onLaunched={onLaunched} />
        <InterviewLauncher onLaunched={onLaunched} />
        <VerifyLauncher packs={packs ?? []} onLaunched={onLaunched} />
      </div>

      <Card>
        <CardHeader className="flex flex-row items-center justify-between">
          <CardTitle className="flex items-center gap-2 text-sm">
            <HistoryIcon className="size-4 text-muted-foreground" />
            {t("history.sectionTitle")}
          </CardTitle>
          <Button size="icon" variant="ghost" onClick={() => void loadJobs()} aria-label={t("refresh")}>
            <RefreshCwIcon />
          </Button>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">{historyBody}</CardContent>
      </Card>
    </div>
  );
}
