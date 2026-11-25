# 领域包评审 — {{.PackName}}（生成的草稿）

本目录由 ARTEX-anything 设置向导 v{{.WizardVersion}} 根据下方答案快照生成。它只是**起点，不是成品**：守则、守卫规则与验证器接线均根据你的答案和参考 dev 包起草，真正投入使用前需要人工过一遍。

## 评审清单

- [ ] 清单（manifest）：通读 `pack.yaml`。检查 `description`、`keywords`、实体身份（`dedupKey` / `softIdentity`）以及 finding 载荷模式——这些决定了图把什么当作地面真相，此处的错误之后极难挽回。
- [ ] 验证器：目标模板绑定到 `{{.ProverName}}` 验证器（kind: {{.ProverKind}}）。手工运行一次它的命令，确认行为与声明一致（退出码 / 输出格式）。{{if eq .ProverKind "judge"}}`policies/prover-rubric.md` 中的评审标准是 EDIT-ME 草稿——使用前请换成你真实的质量标准。{{end}}
- [ ] 提示词：阅读 `prompts/planner.md`、`prompts/worker.md`、`prompts/main.md`。这些是 agent 实际遵循的守则；请调整领域词汇以及与你的领域实际不符的规则。
- [ ] 守卫规则：deny/ask 模式原样来自你的答案——检查它们既不过窄（正则漏掉变体）也不过宽（挡住正当工作）。`policies/tool-judge.md` 中的工具评审策略是领域中立的；请按你的环境收紧其 Deny/Ask 列表。
- [ ] 工具：每条声明的 CLI 工具都在任务工作区内运行。确认命令、超时与输出格式；若存在 `run_prover`，确认它与验证器命令一致。
- [ ] 变量：secret 只从环境解析。确认每个 secret 已在引擎运行处配置好，且均未提交进版本库。
- [ ] 校验：任何修改之后，`pack.ValidatePack(dir)` 必须通过。
- [ ] 冒烟测试：让引擎对一个小的真实任务跑一遍，并读一读它产出的图——提示词只有在真实使用中才能证明好用。

## 答案快照

以下内容生成了本领域包。你可以修改答案后重新生成，也可以直接修改生成的文件——一旦手工修改，就请停止重新生成（向导会覆盖你的手工修改）。

```yaml
{{.AnswersYAML}}
```
