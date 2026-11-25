"use client";

import * as React from "react";

import { FolderCheckIcon, PackageIcon, PlayIcon, RefreshCwIcon, TerminalIcon, XIcon } from "lucide-react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { Job, JobStatus, PackInfo } from "@/lib/types";

// Packs — the installed pack list (GET /api/packs?validate=1, validation is
// on-demand server-side) plus the three pack-build job launchers:
//   wizard    — paste a survey answers YAML → generates a pack
//   interview — describe the domain → LLM surveyor → wizard path
//   verify    — structural (L0) / provers-build (L1) gate over a pack
// Job progress polls GET /api/jobs/:id every 2s and renders the log tail in a
// terminal-style block; a finished wizard/interview offers a packs refresh.

const JOB_TONE: Record<JobStatus, string> = {
  running: "bg-blue-500/15 text-blue-600 dark:text-blue-400 border-blue-500/20",
  done: "bg-emerald-500/15 text-emerald-600 dark:text-emerald-400 border-emerald-500/20",
  error: "bg-red-500/15 text-red-600 dark:text-red-400 border-red-500/20",
};

function StatusBadgeFor({ status }: { status: JobStatus }) {
  const t = useTranslations("packs.job");
  const tone = JOB_TONE[status];
  return (
    <Badge variant="outline" className={tone}>
      {t(`status.${status}`)}
    </Badge>
  );
}

// JobPanel polls one job and renders its terminal tail.
function JobPanel({ jobId, kind, onDone }: { jobId: string; kind: string; onDone: () => void }) {
  const t = useTranslations("packs.job");
  const [job, setJob] = React.useState<Job | null>(null);
  const doneNotified = React.useRef(false);

  React.useEffect(() => {
    setJob(null);
    doneNotified.current = false;
    let alive = true;
    const load = () =>
      api
        .job(jobId)
        .then((j) => {
          if (!alive) return;
          setJob(j);
          if (j.status !== "running" && !doneNotified.current) {
            doneNotified.current = true;
            if (j.status === "error") {
              toast.error(`${t("failedToast")}: ${j.error ?? "—"}`);
            } else {
              toast.success(t("doneToast"));
            }
            onDone();
          }
        })
        .catch(() => {
          // transient poll failure — the 2s interval retries
        });
    void load();
    const timer = setInterval(load, 2000);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, [jobId, t, onDone]);

  let jobText = t("loading");
  if (job) jobText = job.log.length > 0 ? job.log.join("\n") : t("noLog");
  return (
    <Card>
      <CardHeader>
        <div className="flex flex-wrap items-center gap-2">
          <TerminalIcon className="size-4 text-muted-foreground" />
          <CardTitle className="text-sm">
            {t("title", { kind })} · <code className="font-mono text-xs">{jobId}</code>
          </CardTitle>
          {job && <StatusBadgeFor status={job.status} />}
          {job?.error && <span className="text-destructive text-xs">{job.error}</span>}
        </div>
      </CardHeader>
      <CardContent className="flex flex-col gap-2">
        <pre className="max-h-56 min-h-16 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-3 font-mono text-[11px] leading-relaxed">
          {jobText}
        </pre>
        {job?.status === "done" && job.result != null && (
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <FolderCheckIcon className="size-3.5 text-emerald-500" />
            <code className="rounded bg-muted px-1.5 py-0.5 font-mono">{JSON.stringify(job.result)}</code>
            <Button size="sm" variant="outline" onClick={onDone}>
              <RefreshCwIcon />
              {t("refreshPacks")}
            </Button>
          </div>
        )}
      </CardContent>
    </Card>
  );
}

function WizardLauncher({ onLaunched }: { onLaunched: (id: string, kind: string) => void }) {
  const t = useTranslations("packs.wizard");
  const [answersYaml, setAnswersYaml] = React.useState("");
  const [outDir, setOutDir] = React.useState("");
  const [busy, setBusy] = React.useState(false);

  async function launch() {
    setBusy(true);
    try {
      const params: Record<string, unknown> = { answers: answersYaml };
      if (outDir.trim()) params.out_dir = outDir.trim();
      const created = await api.jobCreate({ kind: "wizard", params });
      toast.success(t("launched", { id: created.id }));
      setAnswersYaml("");
      setOutDir("");
      onLaunched(created.id, "wizard");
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
        <div className="flex flex-col gap-1.5">
          <Label htmlFor="wizard-outdir">
            {t("outDir")} <span className="text-muted-foreground text-xs">({t("optional")})</span>
          </Label>
          <Input id="wizard-outdir" value={outDir} onChange={(e) => setOutDir(e.target.value)} />
        </div>
        <Button size="sm" onClick={() => void launch()} disabled={busy || !answersYaml.trim()}>
          <PlayIcon />
          {t("launch")}
        </Button>
      </CardContent>
    </Card>
  );
}

function InterviewLauncher({ onLaunched }: { onLaunched: (id: string, kind: string) => void }) {
  const t = useTranslations("packs.interview");
  const [description, setDescription] = React.useState("");
  const [busy, setBusy] = React.useState(false);

  async function launch() {
    setBusy(true);
    try {
      const created = await api.jobCreate({ kind: "interview", params: { description } });
      toast.success(t("launched", { id: created.id }));
      setDescription("");
      onLaunched(created.id, "interview");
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

function VerifyLauncher({ packs, onLaunched }: { packs: PackInfo[]; onLaunched: (id: string, kind: string) => void }) {
  const t = useTranslations("packs.verify");
  const [pack, setPack] = React.useState("");
  const [level, setLevel] = React.useState("1");
  const [workdir, setWorkdir] = React.useState("");
  const [busy, setBusy] = React.useState(false);

  React.useEffect(() => {
    setPack((cur) => cur || packs[0]?.name || "");
  }, [packs]);

  async function launch() {
    setBusy(true);
    try {
      const params: Record<string, unknown> = { pack, level: Number(level) };
      if (workdir.trim()) params.workdir = workdir.trim();
      const created = await api.jobCreate({ kind: "verify", params });
      toast.success(t("launched", { id: created.id }));
      onLaunched(created.id, "verify");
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
                  <SelectItem key={p.dir} value={p.name}>
                    {p.name}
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
        <div className="flex flex-col gap-1.5">
          <Label htmlFor="verify-workdir">
            {t("workdir")} <span className="text-muted-foreground text-xs">({t("optional")})</span>
          </Label>
          <Input id="verify-workdir" value={workdir} onChange={(e) => setWorkdir(e.target.value)} />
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
  const [job, setJob] = React.useState<{ id: string; kind: string } | null>(null);

  const load = React.useCallback(async () => {
    try {
      const r = await api.packs(true);
      setPacks(r.packs);
      setError(null);
    } catch (e) {
      setError((e as Error).message);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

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
                <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs">{p.name}</code>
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
        <WizardLauncher onLaunched={(id, kind) => setJob({ id, kind })} />
        <InterviewLauncher onLaunched={(id, kind) => setJob({ id, kind })} />
        <VerifyLauncher packs={packs ?? []} onLaunched={(id, kind) => setJob({ id, kind })} />
      </div>

      {job && (
        <div className="flex flex-col gap-2">
          <div className="flex items-center justify-between">
            <h2 className="font-semibold text-sm">{t("job.sectionTitle")}</h2>
            <Button size="icon" variant="ghost" onClick={() => setJob(null)} aria-label={t("job.dismiss")}>
              <XIcon />
            </Button>
          </div>
          <JobPanel jobId={job.id} kind={job.kind} onDone={() => void load()} />
        </div>
      )}
    </div>
  );
}
