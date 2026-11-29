# Coding Standards

Rules for the **reviewer** agent, read during review. This file collects judgement calls no guardrail could substitute for; mechanical violations belong in a deterministic check instead (see `docs/agents/` for process rules).

## 注释声称"对齐某常量"时，必须先核实该常量的定义值

A comment claiming alignment with a named constant must be checked against that constant's actual value. Reviewer: open the header and compare, never trust the comment.

注释写"与 X 常量一致/对齐"却没核实过 X 的实际值，是本仓已发生的失实注释模式：一处错误码注释声称"与 server 层 API::NotFound 对齐（-404）"，而 `server/WebApi.h` 里 `NotFound = -500`。

规则：注释里出现"与 X 对齐/一致/同语义"且涉及具体数值（错误码、协议常量、配置默认值）时，评审必须打开 X 的定义处比对数值。不一致即硬伤。写注释的 agent 同样适用：落笔前先 grep X 的定义。
