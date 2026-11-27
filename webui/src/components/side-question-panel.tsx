"use client";

import * as React from "react";

import { CircleSlash, MessageCircleQuestion, Send, X } from "lucide-react";
import { useTranslations } from "next-intl";

import { Markdown } from "@/components/markdown";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { useSideQuestions } from "@/hooks/use-side-questions";
import type { SideQuestionParent } from "@/lib/types";

// SideQuestionPanel — the compact ask-about-this-channel affordance. A small
// toggle button (placed in a transcript header) opens a dismissible input;
// submitting POSTs a side question and streams the answer inline. The answer
// is generated over a FROZEN snapshot taken at admission, so the parent keeps
// running undisturbed — the panel copy says as much.
export function SideQuestionPanel({ parent }: { parent: SideQuestionParent | null }) {
  const t = useTranslations("sideQuestion");
  const [open, setOpen] = React.useState(false);
  const [input, setInput] = React.useState("");
  const side = useSideQuestions(parent);
  const { state } = side;

  if (!parent) return null;

  function submit() {
    const q = input.trim();
    if (!q || side.running) return;
    side.ask(q);
    setInput("");
  }

  return (
    <div className="relative">
      <Button
        variant="ghost"
        size="sm"
        className="h-7 gap-1 px-2 text-muted-foreground text-xs"
        onClick={() => {
          setOpen((o) => !o);
          if (open) side.reset();
        }}
        title={t("button")}
      >
        {open ? <X className="size-3.5" /> : <MessageCircleQuestion className="size-3.5" />}
        <span className="hidden sm:inline">{t("button")}</span>
      </Button>

      {open && (
        <div className="absolute top-8 right-0 z-20 w-80 max-w-[calc(100vw-2rem)] rounded-lg border bg-card p-3 shadow-lg">
          {state.phase === "idle" && (
            <div className="flex flex-col gap-2">
              <p className="text-muted-foreground text-xs">{t("hint")}</p>
              <Textarea
                value={input}
                onChange={(e) => setInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.shiftKey) {
                    e.preventDefault();
                    submit();
                  }
                }}
                rows={2}
                placeholder={t("placeholder")}
                className="max-h-32 min-h-9 resize-none text-sm"
              />
              <Button size="sm" className="self-end gap-1" disabled={!input.trim()} onClick={submit}>
                <Send className="size-3.5" />
                {t("ask")}
              </Button>
            </div>
          )}

          {side.running && (
            <div className="flex flex-col gap-2">
              <div className="flex items-center gap-2 text-muted-foreground text-xs">
                <Spinner className="size-3.5" />
                {t("thinking")}
              </div>
              <Button variant="outline" size="sm" className="self-end gap-1" onClick={side.cancel}>
                <X className="size-3.5" />
                {t("cancel")}
              </Button>
            </div>
          )}

          {state.phase === "answered" && (
            <div className="flex flex-col gap-2">
              <div className="flex items-center gap-1.5 font-medium text-xs">
                <MessageCircleQuestion className="size-3.5 text-primary" />
                {t("answerTitle")}
              </div>
              <div className="text-sm">
                <Markdown text={state.answer ?? ""} />
              </div>
              <Button variant="ghost" size="sm" className="self-end" onClick={side.reset}>
                {t("dismiss")}
              </Button>
            </div>
          )}

          {(state.phase === "failed" || state.phase === "timed_out" || state.phase === "cancelled") && (
            <div className="flex flex-col gap-2">
              <div className="flex items-center gap-1.5 text-destructive text-xs">
                <CircleSlash className="size-3.5" />
                {state.phase === "failed" && t("failed")}
                {state.phase === "timed_out" && t("timedOut")}
                {state.phase === "cancelled" && t("cancelled")}
              </div>
              {state.error && state.phase === "failed" && (
                <p className="break-words text-muted-foreground text-xs">{state.error}</p>
              )}
              <Button variant="ghost" size="sm" className="self-end" onClick={side.reset}>
                {t("dismiss")}
              </Button>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
