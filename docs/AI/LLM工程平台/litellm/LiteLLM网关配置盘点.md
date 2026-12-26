---
title: LiteLLM 网关配置全景笔记（脱敏版）
sidebar_label: LiteLLM 网关配置盘点
description: LiteLLM 企业网关的模型、团队、虚拟密钥、预算、安全、可观测与运维配置盘点；身份和内部环境信息已脱敏，花费与用量数据保持原值。
---

# LiteLLM 网关配置全景笔记（脱敏版）

:::info 脱敏说明
网关及云资源地址使用保留示例域名；用户、团队、密钥别名、密钥指纹和对象 ID 均使用匿名占位符。同一对象在全文中的编号保持一致，模型配置、风险项、用量、性能和全部花费数据保持原值。
:::

> 采集时间：2026-12-23 10:15–10:35（GMT+8）
> 采集方式：只读浏览 LiteLLM 管理后台 + 只读调用网关 GET 接口，**未做任何修改**
> 网关版本：LiteLLM **v1.108.5**（含 Enterprise 回调/钩子）
> 后台地址：https://ai-gw.example.com/ui/
> 登录身份：`admin-user`（proxy_admin / Admin）

---

## 一、总览速览

| 维度 | 数量/状态 |
|---|---|
| 模型部署（deployment） | 13 个，对外暴露 7 个模型名 |
| 模型组（model group） | 7 个（codex-auto-review / gpt / gpt-6.3-astra / deepseek-v4.1-flash / glm-5.3 / glm-5.4 / glm-5.3-flash） |
| 虚拟密钥（Virtual Keys） | **109 个**（全部 Active） |
| 团队（Teams） | 14 个 |
| 内部用户（Internal Users） | 25 个（全部 `internal_user_viewer`） |
| 预算对象（Budgets） | 98 个 |
| MCP Server | 3 个（智谱 zread / web_reader / web_search_prime） |
| Guardrail | 1 个（custom_code，pre_call） |
| Policy | 1 个 + 1 条附件（绑定到 key-024 的 key） |
| Access Groups | 0（未创建） |
| Organizations | 企业版功能，未启用 |
| Skills / Agents / Memory / Prompts / Search Tools / Vector Stores / Workflow Runs | 均为空 |
| 近 7 天花费 | **\$3,101.47**（请求 96,195，成功率 91.4%，8.9B tokens，其中 8.3B 为缓存读） |
| 近 7 天平均延迟 | 9.8s，平均 \$0.0254/请求 |

---

## 二、模型与端点（Models + Endpoints）

共 13 条部署，**全部来自网关服务端的 `config.yaml`**（UI 的 Created By 显示 "Defined in config"，Credentials = Manual，Team ID / Model Access Group 全空；接口 `/model/info` 里 13 条的 `model_info.db_model` 全部为 `false`）。健康检查 13/13 全部 healthy。

> **含义**：这 13 条在后台 UI 上点不开也改不了，UI 的 Add Model 只能新增 DB 模型。要增删改模型只能改服务器 config.yaml 后重启。配置文件原文未获取到（`/config/yaml` 需 POST 且企业版授权）。

| 模型名（对外） | 实际模型 | 上游 / API Base | 副本数 | 权重 | 限流 | 输入价 $/1M | 输出价 $/1M | 上下文 |
|---|---|---|---|---|---|---|---|---|
| codex-auto-review | azure/gpt-6.3-astra | Azure `azure-resource.example.com`（West US 3，api_version 2025-04-01-preview） | 1 | - | **rpm=2** | 8.00 | 40.00 | 922K in / 128K out |
| gpt | azure/gpt-6.3-astra | 同上 | 1 | - | - | 8.00 | 40.00 | 922K / 128K |
| gpt-6.3-astra | azure/gpt-6.3-astra | 同上 | 1 | - | - | 8.00 | 40.00 | 922K / 128K |
| deepseek-v4.1-flash | volcengine/ep-******** | 火山引擎（未配 api_base，走默认） | 1 | - | - | 0.38 | 1.40 | 未声明 |
| glm-5.3 | zai/glm-5.3 | 智谱 `open.bigmodel.cn/api/coding/paas/v4` | **3** | 15 | - | 1.14 | 4.00 | 1.0M / 128K |
| glm-5.4 | zai/glm-5.4 | 同上 | **3** | 15 | - | 1.14 | 4.00 | 1.0M / 128K |
| glm-5.3-flash | zai/glm-5.3-flash | 同上 | **3** | 15 | - | 0.38 | 1.40 | 1,048,576 / 128K |

要点：
- Azure 三个模型名（`gpt` / `gpt-6.3-astra` / `codex-auto-review`）实际指向**同一个** Azure 部署，只有 `codex-auto-review` 额外限了 rpm=2。
- 智谱三个模型各 3 副本、权重均为 15，用于负载均衡。
- Azure GPT-6.3-astra 支持 prompt caching（cache_read \$0.4/1M，cache_creation \$10/1M，>272K 档位另算）。
- 模型能力标签：Azure 侧支持 vision / function calling / parallel function calling / reasoning / web search / computer use / pdf。
- 模型访问授权（access_via_team_ids，逐条核实）：`codex-auto-review` 7 个团队、`gpt` 8 个、`gpt-6.3-astra` 11 个、`deepseek-v4.1-flash` / `glm-5.3` / `glm-5.3-flash` 各 13 个、`glm-5.4` 14 个（全部团队）。完整名单见「十七」。
- 部署级其他参数：Azure 3 条带 `organization = ai-platform`；deepseek 带 `use_chat_completions_api = true`；全部 13 条**没有** tpm / timeout / max_retries / priority / tags / max_budget / max_parallel_requests。
- **历史遗留**：花费报表里还出现 `azure/gpt-6.2-sol`、`azure/gpt-6-luna` 等模型名，说明这些模型曾在配置中存在过、现已不在当前 13 条部署里。

### 模型累计花费（/global/spend/models，合计 \$3,534.92）
| 模型 | 累计花费 |
|---|---|
| zai/glm-5.4 | \$1,271.98 |
| azure/gpt-6.3-astra | \$1,239.07 |
| volcengine/ep-********（deepseek） | \$344.57 |
| azure/gpt-6.2-sol（已不在当前部署） | \$273.95 |
| zai/glm-5.3 | \$199.90 |
| zai/glm-5.3-flash | \$132.04 |
| azure/gpt-6-luna（已不在当前部署） | \$70.09 |
| 其他（gpt-6.3-astra / glm-5.3 / glm-5.4 直连名） | \$3.31 |

---

## 三、团队（Teams，14 个）

| 团队 | ID 前缀 | 成员数 | 密钥数 | 允许模型 | 团队累计花费 | 预算周期 | 模型级限流 |
|---|---|---|---|---|---|---|---|
| team-01 | `id-01` | 10 | 9 | glm-5.3、deepseek-v4.1-flash、glm-5.4、glm-5.3-flash、gpt-6.3-astra | \$20040.01 | - | - |
| team-02 | `id-02` | 5 | 6 | all-proxy-models | \$5143.24 | - | - |
| team-03 | `id-03` | 7 | 6 | glm-5.4、glm-5.3、glm-5.3-flash、deepseek-v4.1-flash、gpt-6.3-astra | \$4568.05 | - | - |
| team-04 | `id-04` | 4 | 4 | all-proxy-models | \$4003.23 | - | - |
| team-05 | `id-05` | 2 | 43 | gpt、gpt-6.3-astra、glm-5.4 | \$3385.66 | - | `{'gpt': 150000}` |
| team-06 | `id-06` | 6 | 5 | glm-5.4、glm-5.3、glm-5.3-flash、deepseek-v4.1-flash、gpt-6.3-astra | \$2040.79 | - | `{'gpt-6.3-astra': 60000}` |
| team-07 | `id-07` | 5 | 3 | all-proxy-models | \$1611.37 | - | - |
| team-08 | `id-08` | 4 | 3 | glm-5.4、glm-5.3、glm-5.3-flash、deepseek-v4.1-flash | \$925.29 | - | - |
| team-09 | `id-09` | 6 | 5 | glm-5.4、glm-5.3、glm-5.3-flash、deepseek-v4.1-flash | \$64.23 | - | - |
| team-10 | `id-10` | 7 | 7 | all-proxy-models | \$2.56 | 24h | - |
| team-11 | `id-11` | 16 | 15 | all-proxy-models | \$1.01 | 24h | - |
| team-12 | `id-12` | 3 | 2 | glm-5.4、glm-5.3、glm-5.3-flash、deepseek-v4.1-flash | \$0.37 | - | - |
| team-13 | `id-13` | 2 | 0 | all-proxy-models | \$0.00 | - | `{'gpt-6.3-astra': 1}` |
| team-14 | `id-14` | 1 | 0 | all-proxy-models | \$0.00 | - | - |

补充说明：
- 所有团队 `organization_id` 均为空、`blocked=false`、无 team 级 max_budget / tpm / rpm。
- `admin-user`（管理员）在**每个**团队里都是 admin 成员。
- 团队成员预算（team_member_budget_id）多数已配置，指向 Budgets 表里的 `team-<团队>-budget-*`。
- `team-13` 是专门做 gpt-6.3-astra 限流实验的团队（model_rpm_limit=1），无密钥。
- `team-14` 只有管理员一人、无密钥。
- 预算周期 24h 的两个团队（team-11、team-10）下次重置时间 2026-12-23T16:00:00Z（即北京时间 12-24 00:00）。

---

## 四、内部用户（Internal Users，25 个）

全部角色为 `internal_user_viewer`，`max_budget` 均为空（无个人预算），`models` 除 1 人外都是 `no-default-models`。

| 邮箱 | 角色 | 模型范围 | 累计花费 |
|---|---|---|---|
| user-01@example.com | internal_user_viewer | no-default-models | \$3385.66 |
| user-02@example.com | internal_user_viewer | no-default-models | \$892.27 |
| user-03@example.com | internal_user_viewer | no-default-models | \$877.52 |
| user-04@example.com | internal_user_viewer | no-default-models | \$876.31 |
| user-05@example.com | internal_user_viewer | no-default-models | \$474.86 |
| user-06@example.com | internal_user_viewer | all-proxy-models | \$303.55 |
| user-07@example.com | internal_user_viewer | no-default-models | \$261.98 |
| user-08@example.com | internal_user_viewer | no-default-models | \$253.71 |
| user-09@example.com | internal_user_viewer | no-default-models | \$170.82 |
| user-10@example.com | internal_user_viewer | no-default-models | \$169.73 |
| user-11@example.com | internal_user_viewer | no-default-models | \$64.19 |
| user-12@example.com | internal_user_viewer | no-default-models | \$47.54 |
| user-13@example.com | internal_user_viewer | no-default-models | \$31.27 |
| user-14@example.com | internal_user_viewer | no-default-models | \$10.78 |
| user-15@example.com | internal_user_viewer | no-default-models | \$2.32 |
| user-16@example.com | internal_user_viewer | no-default-models | \$1.76 |
| user-17@example.com   | internal_user_viewer | no-default-models | \$1.20 |
| user-18@example.com | internal_user_viewer | no-default-models | \$0.12 |
| user-19@example.com | internal_user_viewer | no-default-models | \$0.04 |
| user-20@example.com | internal_user_viewer | no-default-models | \$0.00 |
| user-21@example.com | internal_user_viewer | no-default-models | \$0.00 |
| user-22@example.com | internal_user_viewer | no-default-models | \$0.00 |
| user-23@example.com | internal_user_viewer | no-default-models | \$0.00 |
| user-24@example.com | internal_user_viewer | no-default-models | \$0.00 |
| user-25@example.com | internal_user_viewer | no-default-models | \$0.00 |

**注意（数据不一致）**：`user-12@example.com`、`user-17@example.com`（邮箱后带空格）、`user-15@example.com` 三人的 `team_id` 指向 `team-legacy-id`，**该团队不在当前 14 个团队列表里**（预算表里有 `budget-team-legacy-*`，推测是已删除/隐藏的历史团队残留）。

---

## 五、虚拟密钥（Virtual Keys，109 个，全部 Active）

### 分布统计
| 团队 | 密钥数 | 密钥累计花费（Lifetime Spend 合计） |
|---|---|---|
| team-05 | 43 | \$2,259.62 |
| team-11 | 15 | \$1,801.45 |
| team-01 | 9 | \$3,004.33 |
| team-10 | 7 | \$251.24 |
| team-02 | 6 | \$436.45 |
| team-03 | 6 | \$629.45 |
| team-06 | 5 | \$237.51 |
| team-09 | 5 | \$1.70 |
| team-04 | 4 | \$69.64 |
| team-08 | 3 | \$27.45 |
| team-07 | 3 | \$305.04 |
| team-12 | 2 | \$0.00 |
| 无团队（key-074） | 1 | \$2.15 |
| **合计** | **109** | **≈ \$9,026.04** |

- 模型授权：62 个 = `all-team-models`（跟随团队模型），44 个 = `All Proxy Models`（全网关模型），3 个为白名单（key-075: gpt-6-luna/glm-5.4/glm-5.3-flash；key-089: gpt/gpt-6.3-astra/glm-5.4；key-078: glm-5.3-flash/deepseek-v4.1-flash/glm-5.3+1）。
- 预算重置：66 个在 Dec 24 00:00 重置，40 个 Never（多为 team member 预算），3 个 Dec 28。
- 活跃度：78 个在 12 月有活动，**31 个从未产生花费**（多为 team-05 团队 11 月批量建的实习生 key）。
- 特殊用途 key：`key-079`（team-04）、`key-097`（team-04，供 Langfuse 调用）、`key-078`（team-10，代码评审机器人），后两者无绑定用户。
- team-05 团队 43 个 key 全部挂在同一个内部用户 `user-01@example.com` 下（教研/产研实习生共用），每人 \$20 日预算。

### 完整密钥明细（按累计花费降序，别名与指纹已脱敏）
| # | 别名 | 密钥 | 团队 | 用户 | 创建 | 最后活跃 | 当前花费/预算 | 累计花费 | 预算重置 | 模型范围 |
|---|---|---|---|---|---|---|---|---|---|---|
| 1 | key-001 | `sk-...****` | team-01 | user-26@example.com | Apr 8, 2026 | Dec 23, 2026 | \$1,783.6611 · \$3.1618 of \$40 (team member) | \$928.9583 | Never | all-team-models |
| 2 | key-002 | `sk-...****` | team-01 | user-27@example.com | Jun 17, 2026 | Dec 22, 2026 | \$0.00 of \$80 | \$701.1689 | Dec 24, 00:00:00 | all-team-models |
| 3 | key-003 | `sk-...****` | team-01 | user-28@example.com | Sep 23, 2026 | Dec 22, 2026 | \$0.00 · Unlimited | \$686.0489 | Dec 24, 00:00:00 | all-team-models |
| 4 | key-004 | `sk-...****` | team-03 | user-29@example.com | Jun 12, 2026 | Dec 22, 2026 | < \$0.0001 of \$30 | \$374.0141 | Dec 24, 00:00:00 | all-team-models |
| 5 | key-005 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 23, 2026 | \$3.1538 of \$20 | \$349.8750 | Dec 24, 00:00:00 | All Proxy Models |
| 6 | key-006 | `sk-...****` | team-11 | user-04@example.com | Sep 2, 2026 | Dec 22, 2026 | \$735.0845 · Unlimited | \$324.4791 | Never | all-team-models |
| 7 | key-007 | `sk-...****` | team-11 | user-30@example.com | Jun 25, 2026 | Dec 21, 2026 | \$299.0358 · Unlimited | \$300.2156 | Never | all-team-models |
| 8 | key-008 | `sk-...****` | team-11 | user-31@example.com | Apr 30, 2026 | Dec 22, 2026 | < \$0.0001 of \$30 | \$286.0039 | Dec 24, 00:00:00 | all-team-models |
| 9 | key-009 | `sk-...****` | team-11 | user-32@example.com | Apr 22, 2026 | Dec 22, 2026 | \$1,664.9062 · Unlimited | \$273.4569 | Never | all-team-models |
| 10 | key-010 | `sk-...****` | team-11 | user-33@example.com | Jun 24, 2026 | Dec 22, 2026 | \$436.4181 · Unlimited | \$209.4887 | Never | all-team-models |
| 11 | key-011 | `sk-...****` | team-03 | user-34@example.com | Jun 12, 2026 | Dec 23, 2026 | \$243.0893 · Unlimited | \$198.3520 | Never | all-team-models |
| 12 | key-012 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 23, 2026 | \$1.4970 of \$20 | \$196.4141 | Dec 24, 00:00:00 | All Proxy Models |
| 13 | key-013 | `sk-...****` | team-01 | user-35@example.com | Jun 17, 2026 | Dec 22, 2026 | < \$0.0001 of \$30 | \$190.7506 | Dec 24, 00:00:00 | all-team-models |
| 14 | key-014 | `sk-...****` | team-06 | user-36@example.com | Jul 8, 2026 | Dec 22, 2026 | \$300.9109 · \$0.00 of \$25 (team member) | \$187.0086 | Never | all-team-models |
| 15 | key-015 | `sk-...****` | team-01 | user-37@example.com | Jun 17, 2026 | Dec 23, 2026 | \$787.0747 · Unlimited | \$168.9382 | Never | all-team-models |
| 16 | key-016 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 23, 2026 | \$0.0001 of \$20 | \$155.0676 | Dec 24, 00:00:00 | All Proxy Models |
| 17 | key-017 | `sk-...****` | team-07 | user-38@example.com | Oct 14, 2026 | Dec 22, 2026 | \$828.3152 · Unlimited | \$144.4240 | Never | All Proxy Models |
| 18 | key-018 | `sk-...****` | team-01 | user-39@example.com | Jun 17, 2026 | Dec 22, 2026 | \$0.00 of \$30 | \$143.8502 | Dec 24, 00:00:00 | all-team-models |
| 19 | key-019 | `sk-...****` | team-02 | user-06@example.com | Nov 3, 2026 | Dec 22, 2026 | \$303.5534 · Unlimited | \$134.8791 | Never | all-team-models |
| 20 | key-020 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | \$0.00 of \$20 | \$131.5641 | Dec 24, 00:00:00 | All Proxy Models |
| 21 | key-021 | `sk-...****` | team-01 | user-03@example.com | Aug 7, 2026 | Dec 23, 2026 | \$0.1503 of \$30 | \$125.5957 | Dec 24, 00:00:00 | all-team-models |
| 22 | key-022 | `sk-...****` | team-07 | user-05@example.com | Sep 7, 2026 | Dec 21, 2026 | \$0.00 of \$30 | \$124.9449 | Dec 24, 00:00:00 | All Proxy Models |
| 23 | key-023 | `sk-...****` | team-11 | user-40@example.com | Jun 24, 2026 | Dec 22, 2026 | \$639.4881 · Unlimited | \$123.0680 | Never | all-team-models |
| 24 | key-024 | `sk-...****` | team-02 | - | Apr 23, 2026 | Dec 23, 2026 | \$1.0656 of \$30 | \$120.8004 | Dec 24, 00:00:00 | all-team-models |
| 25 | key-025 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | \$0.00 of \$20 | \$118.3236 | Dec 24, 00:00:00 | All Proxy Models |
| 26 | key-026 | `sk-...****` | team-02 | user-41@example.com | Apr 10, 2026 | Dec 23, 2026 | \$1.9771 · \$1.9771 of \$25 (team member) | \$111.2874 | Dec 24, 00:00:00 | all-team-models |
| 27 | key-027 | `sk-...****` | team-11 | user-42@example.com | Apr 14, 2026 | Dec 23, 2026 | \$1.1743 of \$200 | \$108.3865 | Dec 24, 00:00:00 | all-team-models |
| 28 | key-028 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 23, 2026 | \$2.0979 of \$20 | \$108.1080 | Dec 24, 00:00:00 | All Proxy Models |
| 29 | key-029 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | \$0.00 of \$20 | \$96.2608 | Dec 24, 00:00:00 | All Proxy Models |
| 30 | key-030 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | \$0.00 of \$20 | \$94.4515 | Dec 24, 00:00:00 | All Proxy Models |
| 31 | key-031 | `sk-...****` | team-05 | user-01@example.com | Nov 10, 2026 | Dec 22, 2026 | \$0.00 of \$20 | \$89.7404 | Dec 24, 00:00:00 | all-team-models |
| 32 | key-032 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 23, 2026 | \$4.1123 of \$20 | \$88.2397 | Dec 24, 00:00:00 | All Proxy Models |
| 33 | key-033 | `sk-...****` | team-10 | user-43@example.com | Apr 13, 2026 | Dec 22, 2026 | < \$0.0001 of \$30 | \$87.7538 | Dec 24, 00:00:00 | all-team-models |
| 34 | key-034 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | < \$0.0001 of \$20 | \$86.6492 | Dec 24, 00:00:00 | All Proxy Models |
| 35 | key-035 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | < \$0.0001 of \$20 | \$86.5029 | Dec 24, 00:00:00 | All Proxy Models |
| 36 | key-036 | `sk-...****` | team-10 | user-44@example.com | Apr 13, 2026 | Dec 22, 2026 | \$151.5724 · \$0.00 of \$25 (team member) | \$82.2141 | Never | all-team-models |
| 37 | key-037 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 23, 2026 | \$0.5693 of \$20 | \$79.8447 | Dec 24, 00:00:00 | All Proxy Models |
| 38 | key-038 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | \$0.00 of \$20 | \$79.1183 | Dec 24, 00:00:00 | All Proxy Models |
| 39 | key-039 | `sk-...****` | team-11 | user-45@example.com | Jun 25, 2026 | Dec 23, 2026 | \$215.9465 · Unlimited | \$74.4893 | Never | all-team-models |
| 40 | key-040 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | \$0.00 of \$20 | \$73.2052 | Dec 24, 00:00:00 | All Proxy Models |
| 41 | key-041 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 23, 2026 | \$3.2237 of \$20 | \$68.4343 | Dec 24, 00:00:00 | All Proxy Models |
| 42 | key-042 | `sk-...****` | team-10 | user-46@example.com | Apr 13, 2026 | Dec 22, 2026 | \$0.00 of \$30 | \$62.7155 | Dec 24, 00:00:00 | all-team-models |
| 43 | key-043 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 21, 2026 | \$0.00 of \$20 | \$59.7541 | Dec 24, 00:00:00 | All Proxy Models |
| 44 | key-044 | `sk-...****` | team-01 | user-47@example.com | Jun 17, 2026 | Dec 22, 2026 | \$0.00 of \$40 | \$59.0236 | Dec 24, 00:00:00 | all-team-models |
| 45 | key-045 | `sk-...****` | team-11 | user-48@example.com | Jun 24, 2026 | Dec 23, 2026 | \$491.3751 · Unlimited | \$57.8773 | Never | all-team-models |
| 46 | key-046 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 18, 2026 | \$0.00 of \$20 | \$57.0935 | Dec 24, 00:00:00 | All Proxy Models |
| 47 | key-047 | `sk-...****` | team-04 | user-49@example.com | Apr 22, 2026 | Dec 22, 2026 | < \$0.0001 of \$30 | \$56.0532 | Dec 24, 00:00:00 | all-team-models |
| 48 | key-048 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 23, 2026 | \$3.4071 of \$20 | \$53.9074 | Dec 24, 00:00:00 | All Proxy Models |
| 49 | key-049 | `sk-...****` | team-06 | user-50@example.com | Apr 3, 2026 | Dec 14, 2026 | \$281.5391 · \$0.00 of \$25 (team member) | \$46.9496 | Never | all-team-models |
| 50 | key-050 | `sk-...****` | team-03 | user-51@example.com | Jun 12, 2026 | Dec 22, 2026 | \$481.3829 · Unlimited | \$44.1852 | Never | all-team-models |
| 51 | key-051 | `sk-...****` | team-02 | user-09@example.com | Dec 11, 2026 | Dec 12, 2026 | \$38.2539 · Unlimited | \$38.2539 | Never | all-team-models |
| 52 | key-052 | `sk-...****` | team-07 | user-18@example.com | Sep 20, 2026 | Dec 23, 2026 | \$308.1900 · Unlimited | \$35.6694 | Never | all-team-models |
| 53 | key-053 | `sk-...****` | team-02 | - | Apr 23, 2026 | Dec 22, 2026 | \$0.00 of \$30 | \$31.2251 | Dec 24, 00:00:00 | all-team-models |
| 54 | key-054 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | \$0.00 of \$20 | \$31.2213 | Dec 24, 00:00:00 | All Proxy Models |
| 55 | key-055 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 21, 2026 | \$0.00 of \$20 | \$30.6360 | Dec 24, 00:00:00 | All Proxy Models |
| 56 | key-056 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | \$0.00 of \$20 | \$29.6679 | Dec 24, 00:00:00 | All Proxy Models |
| 57 | key-057 | `sk-...****` | team-08 | user-02@example.com | Jul 1, 2026 | Dec 17, 2026 | \$66.5090 · \$0.00 of \$25 (team member) | \$25.6907 | Never | all-team-models |
| 58 | key-058 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | \$0.00 of \$20 | \$25.4708 | Dec 24, 00:00:00 | All Proxy Models |
| 59 | key-059 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 21, 2026 | \$0.00 of \$20 | \$23.8180 | Dec 24, 00:00:00 | All Proxy Models |
| 60 | key-060 | `sk-...****` | team-11 | user-52@example.com | May 26, 2026 | Dec 17, 2026 | \$173.5716 · Unlimited | \$18.6375 | Never | all-team-models |
| 61 | key-061 | `sk-...****` | team-10 | user-53@example.com | Apr 13, 2026 | Dec 23, 2026 | \$3.5181 of \$30 | \$18.5528 | Dec 24, 00:00:00 | all-team-models |
| 62 | key-062 | `sk-...****` | team-11 | user-54@example.com | Apr 8, 2026 | Dec 18, 2026 | \$259.0743 · \$0.00 of \$25 (team member) | \$18.1629 | Never | all-team-models |
| 63 | key-063 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 21, 2026 | \$0.00 of \$20 | \$14.7604 | Dec 24, 00:00:00 | All Proxy Models |
| 64 | key-064 | `sk-...****` | team-04 | user-55@example.com | May 8, 2026 | Dec 16, 2026 | \$0.00 of \$30 | \$13.5898 | Dec 24, 00:00:00 | all-team-models |
| 65 | key-065 | `sk-...****` | team-03 | user-10@example.com | Sep 15, 2026 | Dec 22, 2026 | \$0.00 · Unlimited | \$12.8971 | Dec 24, 00:00:00 | all-team-models |
| 66 | key-066 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 18, 2026 | \$0.00 of \$20 | \$8.3487 | Dec 24, 00:00:00 | All Proxy Models |
| 67 | key-067 | `sk-...****` | team-11 | user-56@example.com | Jun 24, 2026 | Dec 22, 2026 | \$222.6835 · Unlimited | \$7.1855 | Never | all-team-models |
| 68 | key-068 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | \$0.00 of \$20 | \$6.8848 | Dec 24, 00:00:00 | All Proxy Models |
| 69 | key-069 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 22, 2026 | \$0.00 of \$20 | \$4.8222 | Dec 24, 00:00:00 | All Proxy Models |
| 70 | key-070 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 17, 2026 | \$0.00 of \$20 | \$4.5312 | Dec 24, 00:00:00 | All Proxy Models |
| 71 | key-071 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 17, 2026 | \$0.00 of \$20 | \$3.9154 | Dec 24, 00:00:00 | All Proxy Models |
| 72 | key-072 | `sk-...****` | team-06 | user-08@example.com | Oct 21, 2026 | Dec 10, 2026 | \$253.7062 · Unlimited | \$3.5558 | Never | all-team-models |
| 73 | key-073 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 17, 2026 | \$0.00 of \$20 | \$2.8235 | Dec 24, 00:00:00 | All Proxy Models |
| 74 | key-074 | `sk-...****` | - | key-074 | Dec 16, 2026 | Dec 22, 2026 | \$2.1533 · Unlimited | \$2.1533 | Never | All Proxy Models |
| 75 | key-075 | `sk-...****` | team-08 | user-16@example.com | Dec 11, 2026 | Dec 11, 2026 | \$1.7613 · Unlimited | \$1.7613 | Never | gpt-6-luna glm-5.4 glm-5.3-flash |
| 76 | key-076 | `sk-...****` | team-09 | user-11@example.com | Jul 17, 2026 | Dec 16, 2026 | \$0.00 of \$30 | \$1.6981 | Dec 24, 00:00:00 | all-team-models |
| 77 | key-077 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Dec 17, 2026 | \$0.00 of \$20 | \$0.1652 | Dec 24, 00:00:00 | All Proxy Models |
| 78 | key-078 | `sk-...****` | team-10 | - | Apr 13, 2026 | Dec 4, 2026 | \$0.00 of \$50 | \$0.0012 | Dec 24, 00:00:00 | glm-5.3-flash deepseek-v4.1-flash glm-5.3 +1 more |
| 79 | key-079 | `sk-...****` | team-04 | - | Nov 23, 2026 | Unknown | \$0.00 · Unlimited | \$0.0000 | Never | all-team-models |
| 80 | key-080 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Nov 6, 2026 | \$0.00 of \$20 | \$0.0000 | Dec 24, 00:00:00 | All Proxy Models |
| 81 | key-081 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Nov 6, 2026 | \$0.00 of \$20 | \$0.0000 | Dec 24, 00:00:00 | All Proxy Models |
| 82 | key-082 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Nov 6, 2026 | \$0.00 of \$20 | \$0.0000 | Dec 24, 00:00:00 | All Proxy Models |
| 83 | key-083 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Nov 6, 2026 | \$0.00 of \$20 | \$0.0000 | Dec 24, 00:00:00 | All Proxy Models |
| 84 | key-084 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Nov 6, 2026 | \$0.00 of \$20 | \$0.0000 | Dec 24, 00:00:00 | All Proxy Models |
| 85 | key-085 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Nov 6, 2026 | \$0.00 of \$20 | \$0.0000 | Dec 24, 00:00:00 | All Proxy Models |
| 86 | key-086 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Nov 6, 2026 | \$0.00 of \$20 | \$0.0000 | Dec 24, 00:00:00 | All Proxy Models |
| 87 | key-087 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Nov 6, 2026 | \$0.00 of \$20 | \$0.0000 | Dec 24, 00:00:00 | All Proxy Models |
| 88 | key-088 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Nov 6, 2026 | \$0.00 of \$20 | \$0.0000 | Dec 24, 00:00:00 | All Proxy Models |
| 89 | key-089 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Nov 6, 2026 | \$0.00 of \$20 | \$0.0000 | Dec 24, 00:00:00 | gpt gpt-6.3-astra glm-5.4 |
| 90 | key-090 | `sk-...****` | team-05 | user-01@example.com | Nov 6, 2026 | Nov 10, 2026 | \$0.00 of \$20 | \$0.0000 | Dec 24, 00:00:00 | All Proxy Models |
| 91 | key-091 | `sk-...****` | team-06 | user-07@example.com | Oct 21, 2026 | Nov 16, 2026 | \$261.9759 · Unlimited | \$0.0000 | Never | all-team-models |
| 92 | key-092 | `sk-...****` | team-12 | user-20@example.com | Sep 20, 2026 | Sep 23, 2026 | \$0.3709 · Unlimited | \$0.0000 | Never | all-team-models |
| 93 | key-093 | `sk-...****` | team-09 | user-21@example.com | Aug 12, 2026 | Unknown | \$0.00 of \$50 | \$0.0000 | Dec 28, 00:00:00 | all-team-models |
| 94 | key-094 | `sk-...****` | team-09 | user-22@example.com | Aug 12, 2026 | Unknown | \$0.00 of \$50 | \$0.0000 | Dec 28, 00:00:00 | all-team-models |
| 95 | key-095 | `sk-...****` | team-09 | user-19@example.com | Aug 12, 2026 | Sep 17, 2026 | \$0.00 of \$50 | \$0.0000 | Dec 28, 00:00:00 | all-team-models |
| 96 | key-096 | `sk-...****` | team-12 | user-23@example.com | Aug 7, 2026 | Unknown | \$0.00 · Unlimited | \$0.0000 | Never | all-team-models |
| 97 | key-097 | `sk-...****` | team-04 | - | Jul 31, 2026 | Jul 31, 2026 | \$0.00 of \$30 | \$0.0000 | Dec 24, 00:00:00 | all-team-models |
| 98 | key-098 | `sk-...****` | team-11 | user-12@example.com | Jul 28, 2026 | Aug 27, 2026 | \$47.5443 · Unlimited | \$0.0000 | Never | all-team-models |
| 99 | key-099 | `sk-...****` | team-03 | user-24@example.com | Jul 27, 2026 | Aug 24, 2026 | \$0.00 · Unlimited | \$0.0000 | Never | all-team-models |
| 100 | key-100 | `sk-...****` | team-02 | user-14@example.com | Jul 27, 2026 | Oct 13, 2026 | \$10.7794 · \$0.00 of \$25 (team member) | \$0.0000 | Never | all-team-models |
| 101 | key-101 | `sk-...****` | team-08 | user-13@example.com | Jul 22, 2026 | Sep 8, 2026 | \$31.2671 · \$0.00 of \$25 (team member) | \$0.0000 | Never | all-team-models |
| 102 | key-102 | `sk-...****` | team-09 | user-25@example.com | Jul 17, 2026 | Unknown | \$0.00 · Unlimited | \$0.0000 | Never | all-team-models |
| 103 | key-103 | `sk-...****` | team-06 | user-57@example.com | Jun 24, 2026 | Aug 6, 2026 | \$6.9067 · \$0.00 of \$25 (team member) | \$0.0000 | Never | all-team-models |
| 104 | key-104 | `sk-...****` | team-10 | user-58@example.com | Jun 24, 2026 | Aug 28, 2026 | \$3.4231 · Unlimited | \$0.0000 | Never | all-team-models |
| 105 | key-105 | `sk-...****` | team-11 | user-59@example.com | Jun 23, 2026 | Sep 23, 2026 | \$0.1653 · Unlimited | \$0.0000 | Never | all-team-models |
| 106 | key-106 | `sk-...****` | team-01 | user-60@example.com | Jun 17, 2026 | Unknown | \$0.00 · Unlimited | \$0.0000 | Never | all-team-models |
| 107 | key-107 | `sk-...****` | team-03 | user-61@example.com | Jun 12, 2026 | Oct 8, 2026 | \$1.0699 · Unlimited | \$0.0000 | Never | all-team-models |
| 108 | key-108 | `sk-...****` | team-11 | user-62@example.com | Apr 22, 2026 | Unknown | \$0.00 · Unlimited | \$0.0000 | Never | all-team-models |
| 109 | key-109 | `sk-...****` | team-10 | user-63@example.com | Apr 13, 2026 | Aug 5, 2026 | \$0.00 of \$30 | \$0.0000 | Dec 24, 00:00:00 | all-team-models |

---

## 六、预算（Budgets，98 个）

- 绝大多数是**按天重置**的个人/团队成员预算：\$20 / \$25 / \$30 / \$40 / \$50 五个档位，`budget_duration` = 1d 或 24h，下次重置 2026-12-23T16:00:00Z。
- 团队级预算（`team-<名>-budget-*`）：多数 \$40/24h；`budget-team-11-***`、`budget-team-01-***`、`budget-team-04-***` 为 Unlimited。
- 遗留零值预算（max_budget=0.0，2026-05-06 创建）：`budget-team-14-***`、`budget-team-06-***`、`budget-team-02-***`、`budget-team-01-***`、`budget-team-11-***`、`budget-team-04-***` —— 看起来是 5 月迁移时留下的废弃预算。
- 一个手工命名的预算 ID 就叫 `30$`（\$30/24h）。
- 一个无周期的大额预算 `budget-001` = \$2,000（2026-05-06 创建，从未重置）。
- 预算设置里 `budget-team-01-***` 与 `budget-team-11-***` 的 RPM 设为 1。

---

## 七、MCP Servers（3 个，全部智谱）

| 名称 | 描述 | URL | 传输 | 鉴权 | 允许工具 | allow_all_keys | 创建时间 |
|---|---|---|---|---|---|---|---|
| zread | 智普开源仓库 | `open.bigmodel.cn/api/mcp/zread/mcp` | http | api_key | search_doc、read_file、get_repo_structure（白名单强制） | 是 | 2026-06-17 |
| web_reader | 智普网页读取 | `open.bigmodel.cn/api/mcp/web_reader/mcp` | http | api_key | webReader（白名单强制） | 是 | 2026-06-17 |
| web_search_prime | 智普联网搜索 | `open.bigmodel.cn/api/mcp/web_search_prime/mcp` | http | api_key | 未限制（全部工具） | **否** | 2026-06-17 |

- 三者 `teams`、`mcp_access_groups` 均为空；`is_public=false`；`approval_status=active`；`available_on_public_internet=true`。
- Toolsets（工具集）：**0 个**。MCP 访问组：**0 个**。当前活跃 MCP 会话：**0**。
- 后台健康状态显示 "Checking"（未完成检查），`last_health_check` 为空。
- 客户端接入地址：`https://ai-gw.example.com/mcp`（全部工具）或 `/mcp/<server_name>`（单个），Header 用 `x-litellm-api-key: Bearer <虚拟密钥>`。

---

## 八、Guardrails（1 个）

| 项 | 值 |
|---|---|
| ID | `guardrail-001` |
| 名称 | `gpt63-input-100k-key-024` |
| 类型 | `custom_code`（自定义 Python 代码） |
| 模式 | `pre_call`（请求前拦截） |
| 默认开启 | 否（Default Off） |
| 动作 | block（`fail_on_error=true`，`unreachable_fallback=fail_closed`） |
| 创建/更新 | 2026-12-19 18:10:02 |

拦截逻辑（原文）：
```python
def apply_guardrail(inputs, request_data, input_type):
    model = inputs.get("model") or request_data.get("model")
    if input_type != "request" or model not in ("gpt", "gpt-6.3-astra", "azure/gpt-6.3-astra"):
        return allow()
    total = 0
    for text in inputs.get("texts") or []:
        total = total + char_count(text)
    for field in ("tools", "tool_calls"):
        for item in inputs.get(field) or []:
            total = total + char_count(str(item))
    if total > 100000:
        return block("GPT-6.3 input exceeds 100000 characters. Shorten the context or start a new chat.")
    return allow()
```
即：**只对 gpt / gpt-6.3-astra / azure/gpt-6.3-astra 生效，输入（含 tools/tool_calls）超过 10 万字符就拒绝**。

### Guardrails Monitor（近 7 天）
- 总评估 661 次，拦截 52 次，通过率 92.1%，失败率 7.9%，平均附加延迟 0ms，Guardrail 成本 —。

---

## 九、Policies（1 个策略 + 1 条附件）

**策略** `key-024-gpt63-100k-chars`（版本 1，production，2026-12-19 18:13:58）
- 描述：无；继承：无
- Guardrails (Add)：`gpt63-input-100k-key-024`；Guardrails (Remove)：无
- 模型条件（正则）：`^(gpt|gpt-6[.]3-astra|azure/gpt-6[.]3-astra)$`

**附件** `policy-attachment-001`（2026-12-19 18:15:57）
- 绑定到 **Key = `key-024`**（不是团队、不是模型、不是 tag）
- Teams / Models / Tags / Priority / Default 均为空

也就是说：这条 10 万字符限制**只对 key-024 这一个虚拟密钥生效**。

---

## 十、路由与可靠性（Router Settings）

| 项 | 值 |
|---|---|
| 路由策略 | `simple-shuffle` |
| Enable Tag Filtering | false |
| Allowed Fails | 1 |
| Cooldown Time | 30 s |
| Number of Retries | 2 |
| Timeout | 6000 s |
| Retry After | 0 |
| Model Group Alias | 空 `{}` |
| Enable Weighted Failover | false |
| Tag Routing Prefix | 空 |
| Fallback on Unsupported Params | true |
| Routing Groups | **0 个** |
| Fallbacks | **未配置**（主模型失败不会自动切备用模型） |
| Prompt Caching（自动 Anthropic 缓存注入） | 关闭，TTL 空 |
| System messages first for OpenAI | 关闭 |
| 并发/队列类设置（max_in_flight、max_queued、max_parallel_requests、global_max_parallel_requests、user_api_key_cache_max_size、max_request_size_mb 等） | **全部为空**（未设限） |

---

## 十一、日志、回调与告警

### 活跃 Logging Callbacks（4 个，均 Success & Failure）
| 回调 | 说明 |
|---|---|
| `smtp_email` | 企业版邮件通知（飞书 SMTP） |
| `prometheus` | Prometheus 指标 |
| `Langfuse` | Langfuse Prompt Management（提示词管理/追踪） |
| `session_age.handler` | 会话时长统计 |

内部还挂载了大量代理钩子：模型级预算限制、虚拟密钥模型预算限制、并行请求限制 v3、max_iterations、每会话预算、敏感数据路由、prompt cache 预测、加密内容亲和、部署亲和、模型限流、cache_control 检查、Responses ID 安全、Skills 注入、AutoRouter 基线缓存、Managed Files、Managed Vector Stores、Shadow Eval、Service Logging，以及上面那条 custom_code guardrail。请求超时 `litellm.request_timeout = 6000`。

### 邮件告警（SMTP，已启用）
- SMTP：`smtp.feishu.cn:587`，TLS=True，账号 `notify@example.com`（密码已配置，页面掩码显示）
- 已开启的邮件事件：**Virtual Key Created、New User Invitation、Virtual Key Rotated、Soft Budget Crossed、Max Budget Alert**
- 未开启：LLM 异常、响应过慢、请求挂起、用户消费阈值、消费异常检测、数据库异常、周/月报表、Outage 告警、区域 Outage、模型弃用警告
- MS Teams Webhook：空

### 告警参数
| 参数 | 值 |
|---|---|
| slack_alerting | false |
| daily_report_frequency | 43200（12h） |
| report_check_interval | 300 |
| budget_alert_ttl | 86400 |
| outage_alert_ttl / region_outage_alert_ttl | 60 / 60 |
| minor / major outage threshold | 5 / 10 |
| max_outage_alert_list_size | 10 |
| daily / monthly spend per user threshold | 未设 |
| spend_anomaly_multiplier / baseline_days / min_spend | 3.0 / 7 / \$10 |
| user_spend_check_interval | 3600 |

### 日志留存（Logging Settings）
- **Store Prompts in Spend Logs：已开启**（提示词会写进花费日志）
- 最大保留期：**7d**
- 清理批大小 / 最大批数 / 运行预算 / 批超时：均未设置

---

## 十二、缓存（Response Cache）

- 近 7 天 **命中率 0%，命中 0 次，缓存完成 token 0** —— 响应缓存实际未生效。
- 回调里启用了 `cache`（input/success callback），但 Cache Settings 里 **Redis 连接全空**（URL / Host / Password / Username / DB 均空，仅 Port 默认 6379，类型 Node 单实例）。
- Coordination Redis：未单独配置，代理复用响应缓存的 Redis 连接（即同样为空）。
- 结论：回调开了但没配后端，等于没缓存。

---

## 十三、鉴权与安全（Admin Panel）

| 项 | 状态 |
|---|---|
| SSO | **未配置**（No SSO Configuration Found） |
| 免 SSO 登录入口 | `https://ai-gw.example.com/fallback/login`（页面明示可用） |
| Allowed IPs / UI Access Control | 页面无任何条目（未配置白名单） |
| SCIM | 页面可用，Tenant URL 已生成，**尚未创建 SCIM Token** |
| Hashicorp Vault | 未配置 |
| CyberArk Conjur | 未配置 |
| Plugins | 未注册任何插件 |
| Web Search Interception | 未配置 |
| Admin 账号 | 仅 `admin-user`（页面提示去 Internal Users 添加其他管理员） |

### UI Settings（全部为 false，即全部关闭）
禁用内部用户加模型、禁用团队管理员删成员、公开 AI Hub 需鉴权、转发客户端 Header 到 LLM、转发上游鉴权 Header、Projects(Beta)、Chat 页(Beta)、禁用内部用户 Agents、允许团队管理员用 Agents、禁用内部用户 Vector Stores、允许团队管理员用 Vector Stores、用户搜索限定组织、禁用自定义 key 值、团队成员建 key、各项预算/RPM/TPM 细粒度开关、发布用户横幅（Banner 消息为空，Severity=info）。
- Moyai：未连接。

### 遥测（Telemetry）
- **关闭**（未选择任何上报目的地，"No destination is chosen, so nothing is recorded"）。

---

## 十四、成本追踪（Cost Tracking）
- Provider Discounts（供应商折扣）：未配置
- Fee/Price Margin（加价）：未配置
- Block Unpriced Models：未配置
- 定价计算器：仅工具，无保存数据

### Cost Optimization（近 30 天）
- 记录到的节省：\$0.00（压缩 / 缓存 / Auto-Router 均为 0）
- Prompt Caching 注入带来的总量：\$34,325.65（这是"注入量"不是"节省"）
- 按工具归因花费 Top：exec_command、Bash、Edit、Read、terminal、view_image、bash、Write

---

## 十五、其他功能模块（均为空）

| 模块 | 状态 |
|---|---|
| Skills（Claude Code 技能注册） | 0 个 |
| Agents（A2A） | 0 个 |
| Memory（/v1/memory） | 0 条 |
| Workflow Runs | 0 条（且该功能已标记 deprecated） |
| Prompts（提示词模板） | 0 个 |
| Search Tools（搜索 provider） | 0 个 |
| Vector Stores | 未创建（仅提供创建向导） |
| Access Groups | 0 个 |
| Organizations | 企业版功能，页面提示需要 license |
| Tag Management | 只有动态 spend tag（`cache_key:*`、User-Agent），全部"不控制任何模型" |
| AI Hub 公开模型 | 7 个模型全部 Public = **No**；Useful Links 未添加 |
| Tool Policies | 已发现 4,959 个工具、0 个被拦截、10 个活跃团队；今日新增 3 个待评审（`mcp__codex_app__mark_worktree_archived`、`MemoryRecall`、`MemoryUpdate`），所有已记录工具的 Input/Output Policy 均为 **untrusted** |
| Playground / API Playground / API Reference | 仅工具页，无配置 |

---

## 十六、值得关注的点（只做记录，未做任何改动）

1. **SSO 未配置 + 免 SSO 登录入口开放 + 无 IP 白名单**：拿到账号密码即可从任意 IP 登录管理后台。
2. **响应缓存形同未开**：回调启用但 Redis 连接全空，命中率 0%。
3. **无 Fallback**：主模型失败不会自动切到备用模型，只靠 2 次重试。
4. **无并发/请求大小限制**：max_parallel_requests、max_request_size_mb 等全部为空。
5. **只有一个管理员账号**（`admin-user`），且它是所有 14 个团队的 admin。
6. **日志保留 7 天且默认记录提示词**（Store Prompts in Spend Logs = on），如涉及敏感内容需注意合规。
7. **31 个密钥从未使用**，其中 team-05 团队 11 月批量建的实习生 key 占大头。
8. **3 个内部用户指向不存在的团队** `team-legacy-id`（疑似 历史团队残留），累计花费约 \$51。
9. **模型花费里存在已不在当前部署中的模型**（azure/gpt-6.2-sol \$273.95、azure/gpt-6-luna \$70.09），说明配置里删过模型但历史花费仍在。
10. **6 个零值遗留预算**（max_budget=0.0，2026-05-06），以及一个手工命名成 `30$` 的预算 ID，属于配置卫生问题。
11. **Tool Policies 全 untrusted**：4,959 个已发现工具无一被显式信任或拦截，策略实际未落地。
12. **AI Hub 全部未公开**，Model/Agent/MCP/Skill Hub 对外不可见。

---

## 十七、模型配置位置与五层限制链路（逐字段核实）

### 17.1 模型配置在哪里

| 证据 | 结论 |
|---|---|
| UI「Model Management → Deployed Models」13 条 Created By 全部为 **"Defined in config"** | 模型定义在服务端配置文件 |
| Credentials 全部 **Manual**，Team ID / Model Access Group 全部为空 | 上游凭证硬编码在配置里，接口返回时已掩码 |
| `/model/info` 中 13 条 `model_info.db_model` 全部为 **false** | 非数据库动态添加 |

- **配置位置：网关服务器的 LiteLLM `config.yaml`**。UI 的 Add Model 只能新增 DB 模型，这 13 条在后台点不开、改不了；增删改需改 config.yaml 并重启。
- 配置文件原文**未获取到**：`/config/yaml` 返回 422（需 POST body）且属企业版能力。
- 上游 api_base：
  - Azure：`https://azure-resource.example.com/`（West US 3，api_version `2025-04-01-preview`）
  - 智谱：`https://open.bigmodel.cn/api/coding/paas/v4`
  - 火山：未配 api_base（走 provider 默认）

### 17.2 五层限制

#### ① 部署级（litellm_params，13 条中有值的全部字段）

| 模型名 | 实际模型 | 限制/参数 |
|---|---|---|
| codex-auto-review | azure/gpt-6.3-astra | **rpm = 2**（唯一带 rpm 的部署）、organization=ai-platform |
| gpt | azure/gpt-6.3-astra | organization=ai-platform |
| gpt-6.3-astra | azure/gpt-6.3-astra | organization=ai-platform |
| deepseek-v4.1-flash | volcengine/ep-******** | use_chat_completions_api=true |
| glm-5.3 × 3 副本 | zai/glm-5.3 | 每副本 **weight = 15** |
| glm-5.4 × 3 副本 | zai/glm-5.4 | 每副本 **weight = 15** |
| glm-5.3-flash × 3 副本 | zai/glm-5.3-flash | 每副本 **weight = 15** |

全部 13 条**均未设置**：tpm、timeout、max_retries、priority、tags、max_budget、max_parallel_requests。
上下文上限（model_info）：Azure 922,000 in / 128,000 out；glm-5.3、glm-5.4 为 1,000,000 / 128,000；glm-5.3-flash 为 1,048,576 / 128,000；deepseek 未声明。

#### ② 授权级（access_via_team_ids，模型 ↔ 团队白名单）

| 模型 | 团队数 | 团队名单 |
|---|---|---|
| codex-auto-review | 7 | team-11、team-02、team-14、team-10、team-04、team-13、team-07 |
| gpt | 8 | 上述 7 个 + team-05 |
| gpt-6.3-astra | 11 | 上述 8 个 + team-03、team-01、team-06 |
| deepseek-v4.1-flash | 13 | 上述 11 个 + team-12、team-09、team-08（不含 team-05） |
| glm-5.3 | 13 | 同 deepseek |
| glm-5.3-flash | 13 | 同 deepseek |
| glm-5.4 | 14 | 全部 14 个团队（含 team-05） |

#### ③ 团队级（metadata.model_rpm_limit / model_tpm_limit，14 个团队中仅 3 个设置）

| 团队 | 限制 |
|---|---|
| team-13 | gpt-6.3-astra **rpm = 1**（限流实验团队，无密钥） |
| team-05 | gpt **tpm = 150000** |
| team-06 | gpt-6.3-astra **tpm = 60000** |

其余 11 个团队：团队级 max_budget、rpm_limit、tpm_limit 全部为空。

#### ④ 密钥级（109 个虚拟密钥）

**带硬限流的仅 3 个：**

| 密钥别名 | 团队 | rpm | tpm | max_parallel_requests | 其他 |
|---|---|---|---|---|---|
| key-024 | team-02 | 4 | 60000 | 2 | `rpm_limit_type = guaranteed_throughput`；model_tpm_limit: gpt=60000、gpt-6.3-astra=60000；预算 \$30/24h |
| key-022 | team-07 | - | 150000 | - | models=all-proxy-models；预算 \$30/24h |
| key-038 | team-05 | 1 | - | - | models=[]（跟随团队）；预算 \$20/1d |

**metadata.model_tpm_limit 分布（共 109 个密钥）：**
- **91 个密钥**：gpt-6.3-astra = 150000（其中 key-052、key-009 另限 glm-5.3 = 500000；key-003、key-010 另限 glm-5.3 = 400000）
- **1 个密钥**（key-024）：gpt = 60000、gpt-6.3-astra = 60000
- 即 **92 个密钥限制了 gpt-6.3-astra**；其余 17 个未限制该模型：15 个完全无 model_tpm_limit，key-014（仅 gpt-6-sol = 200000）、key-057（gpt-6-sol = 200000、gpt-6.2-sol = 200000）只限已下线模型

**allowed_routes（路由限制）：**
- 66 个密钥 = `["llm_api_routes"]`：只能调用 LLM API，进不了管理接口
- 43 个密钥 = `[]`（无限制）：team-05 团队 42 个 + team-04 团队 1 个

**key_type = llm_api 的 9 个密钥**：key-074（无团队）、key-075（team-08）、key-051（team-02）、key-079（team-04）、key-031（team-05）、key-019（team-02）、key-091（team-06）、key-072（team-06）、key-017（team-07）

**预算（key 级 max_budget）：** \$20 × 43、\$30 × 16、\$50 × 4、\$40 × 1、\$80 × 1、无（跟随团队成员预算）× 43；周期 1d × 42、24h × 24、7d × 3、无 × 40

**全部密钥均为空/默认的字段**：expires、blocked、soft_budget、model_max_budget、rpm_limit_per_model、tpm_limit_per_model、tpd_limit、team_member_rpm/tpm_limit、user_rpm/tpm_limit、team_rpm/tpm_limit、organization_rpm/tpm_limit、end_user_rpm/tpm_limit、allowed_model_region、router_settings、budget_fallbacks、config；auto_rotate 全部 false

#### ⑤ 内容级（Guardrail + Policy）

- Guardrail `gpt63-input-100k-key-024`（ID `guardrail-001`）：custom_code / pre_call / action=block / `fail_on_error=true` / `unreachable_fallback=fail_closed` / `default_on=false` / `sticky_session_routing=true` / `mask=false`
  - 逻辑：仅对 `gpt`、`gpt-6.3-astra`、`azure/gpt-6.3-astra` 生效；统计 `texts` + `tools` + `tool_calls` 字符总数，**超过 100000 字符即 block**
- Policy `key-024-gpt63-100k-chars`（v1，production，2026-12-19 18:13:58）：模型正则 `^(gpt|gpt-6[.]3-astra|azure/gpt-6[.]3-astra)$`
- 附件 `policy-attachment-001`：**绑定到 Key = `key-024`**，Teams / Models / Tags / Priority / Default 均为空
- 结论：该 10 万字符限制**只对 key-024 一个密钥生效**，其余 108 个密钥不受限

### 17.3 未生效 / 缺失的限制

1. **无 Fallback**：主模型失败不切备用，仅 2 次重试（allowed_fails=1、cooldown 30s、timeout 6000s）
2. **无全局并发与请求大小限制**：max_parallel_requests、max_request_size_mb、max_in_flight、global_max_parallel_requests 全空（仅 key-024 单密钥限并发 2）
3. **无模型级预算**：109 个密钥的 model_max_budget 全空，模型花超不拦截
4. **响应缓存未生效**：回调启用 `cache`，但 Cache Settings 的 Redis URL/Host/Password/Username/DB 全空（仅 Port 默认 6379），近 7 天命中率 0%
5. **密钥级 tpm 限制含已下线模型的遗留值**（当前不生效）：`gpt-6-sol`（200000/100000/300000）、`gpt-6.2-sol`（200000）、`gpt-6-luna`（200000）、`gpt-5.6`（1200000）、`gpt-5.6-terra`（1200000/200000）、`gpt-5.4`（72000）、`gpt-6-astra`（rpm=1）
6. **3 个密钥的 model_tpm_limit 嵌套写错**（`key-008`、`key-027`、`key-062`）：值为 `{"gpt-6.3-astra": 150000, "model_tpm_limit": {"model_tpm_limit": {"gpt-5.4": 100000}}}`，多嵌套一层，那条 gpt-5.4 = 100000 实际不生效
7. Access Groups 0 个、Model Access Group 全空、Provider Discounts / 加价未配、Block Unpriced Models 未勾选

---

## 十八、面试讲述框架（基于本网关真实配置）

> 讲法原则：按「解决什么问题 → 怎么分层设计 → 踩了什么坑 → 怎么改」组织，不要按「配了什么」流水账。数据必须与上文一致，被追问细节时要能落到字段。

### 18.1 30 秒定位

> 这是一个企业内部 AI 模型网关，基于 LiteLLM v1.108.5 自建，部署在 `ai-gw.example.com`。它把 Azure GPT-6.3、智谱 GLM、火山 DeepSeek 三家上游收敛成一个 OpenAI 兼容入口，对内 14 个团队、109 个虚拟密钥发 key。核心价值三件事：**统一入口、成本可控、权限可管**。近 7 天约 9.6 万请求、花费约 \$3,100，成功率 91.4%。

### 18.2 2 分钟主线（四层）

**1. 接入层 —— 统一协议 + 虚拟密钥**
不把上游 API key 交给业务方，业务方只拿网关签发的虚拟密钥，网关在后面换成真实凭证并路由到 Azure / 智谱 / 火山。收益：上游换模型、换账号、换限流，业务侧零改动；密钥泄漏只影响单个 key，可单独吊销。

**2. 模型层 —— 7 个对外模型名 / 13 条部署**
Azure GPT-6.3-astra 挂 3 个别名（`gpt` / `gpt-6.3-astra` / `codex-auto-review`）指向同一部署，用别名做场景隔离——`codex-auto-review` 单独限 rpm=2，因为代码评审是批量任务，不能挤占交互流量。智谱三个模型各 3 副本、weight=15 做负载均衡。模型全部定义在服务端 config.yaml（`db_model=false`），配置即代码，改动可审计，避免有人在 UI 上随手改。

**3. 管控层 —— 五层限制（重点展开）**

| 层 | 手段 | 实例 |
|---|---|---|
| 部署级 | rpm / weight | codex-auto-review rpm=2；智谱 3 副本 weight=15 |
| 授权级 | 模型↔团队白名单 | gpt 仅 8 个团队，glm-5.4 全部 14 个团队 |
| 团队级 | model_rpm_limit / model_tpm_limit | team-05: gpt tpm=15万；team-06: gpt-6.3-astra tpm=6万；team-13: rpm=1 |
| 密钥级 | rpm / tpm / max_parallel_requests / 预算 | key-024: rpm=4、tpm=6万、并发 2、\$30/24h |
| 内容级 | Guardrail + Policy | GPT-6.3 输入超 10 万字符直接 block（仅绑该 key） |

设计要点：**限制挂在密钥上而不是人上**，人员流动只需停用密钥；预算按天重置（\$20~\$80），超限自动停，避免月底账单失控。

**4. 可观测层**
Prometheus 指标 + Langfuse 追踪 + 飞书 SMTP 邮件告警（建 key、密钥轮换、软预算、超预算均通知），花费日志留存 7 天。近 7 天平均延迟 9.8s、平均 \$0.0254/请求；8.9B token 中 8.3B 为缓存读。

### 18.3 三个「发现问题 + 改进方案」（最能体现 ownership）

1. **响应缓存形同未开**
   现象：回调里启用了 `cache`，但 Cache Settings 的 Redis URL/Host/Password 全空，近 7 天命中率 0%。
   影响：多一层回调开销却无收益。
   方案：补齐 Redis 连接，或明确关闭回调。

2. **没有 Fallback**
   现象：主模型失败只靠 2 次重试，不会自动切换备用模型。
   方案：给 glm-5.3 / glm-5.4 之间配 fallback，Azure 侧配智谱兜底；配合 allowed_fails 与 cooldown 调整。

3. **配置卫生**
   现象：92 个密钥的 model_tpm_limit 中，少数混有 gpt-6-sol、gpt-5.6 等已下线模型的遗留值；3 个密钥 JSON 多嵌套一层导致限制失效；6 个 2026-05 遗留的 0 值预算；一个预算 ID 被手工命名成 `30$`。
   方案：加配置巡检脚本，定期比对「密钥上的限制 vs 实际在跑的模型」，清理无效项。

### 18.4 常见追问预案

| 追问 | 答法 |
|---|---|
| 为什么不用云厂商自带 AI 网关？ | 多云多模型（Azure + 智谱 + 火山）需要统一入口和统一计费口径；且要按团队/密钥做细粒度授权与预算，自建可控性更强。 |
| 13 条部署如何保证高可用？ | 智谱侧 3 副本 weight 负载均衡 + cooldown 30s + 2 次重试；Azure 侧目前单副本，属待改进项。 |
| 密钥泄漏怎么办？ | 单密钥吊销与轮换（支持 auto_rotate，当前全为 false）、`allowed_routes` 锁成 `llm_api_routes` 使密钥无法访问管理接口、按密钥限 rpm/tpm 把损失压到可控范围。 |
| 成本怎么控？ | 密钥级日预算 + 软预算告警 + 模型单价透明（如 Azure \$8/\$40 per 1M），配合 prompt caching（近 7 天 8.9B token 中 8.3B 为缓存读）。 |
| 限制为什么分五层？ | 部署级控上游容量、授权级控「谁能用哪个模型」、团队级控部门配额、密钥级控个人用量与预算、内容级控单次请求体积；粒度从粗到细，异常时能定位到具体层。 |

### 18.5 两条注意事项

1. **不要把没做的说成做了**。无 fallback、无全局并发限制、缓存未生效、Tool Policies 4,959 个工具全 untrusted——被问到就承认现状并给改进方案，比硬撑更可信。
2. **安全项慎讲**。SSO 未配置 + `/fallback/login` 免 SSO 入口开放 + 无 IP 白名单 + 仅一个管理员账号——若为本人维护，讲成「我盘点出的高优整改项」；若非本人搭建，讲成「我做过完整配置盘点并识别出这些风险」。不要当成特性讲。

---

## 十九、面试速查：已配置 / 未生效 / 未配置

> 用途：面试时快速判断「哪些能当亮点讲、哪些要坦白、哪些被问到怎么答」。所有数据与上文逐字段核实结果一致。

### 19.1 已配置且真正生效（放心讲，是亮点）

| 能力 | 实际配置 | 面试怎么说 |
|---|---|---|
| **多上游统一接入** | Azure GPT-6.3-astra、智谱 GLM ×3 模型、火山 DeepSeek，共 13 条部署 | 三家上游收敛成一个 OpenAI 兼容入口，业务侧零感知换模型 |
| **虚拟密钥体系** | 109 个 key，对应 14 个团队、25 个内部用户 | 上游真实凭证不外发，业务只拿网关 key，可单点吊销 |
| **模型别名做场景隔离** | 同一 Azure 部署挂 `gpt` / `gpt-6.3-astra` / `codex-auto-review` 三个名字，仅 codex-auto-review 限 rpm=2 | 用别名隔离批量任务与交互流量，避免代码评审挤占在线请求 |
| **负载均衡** | 智谱 3 个模型各 3 副本、weight=15 | 多副本分摊，配合 cooldown 30s + 2 次重试 |
| **团队级模型授权** | 每个模型有团队白名单（7~14 个团队不等，最窄为 codex-auto-review 7 个） | 按团队控制能用哪些模型 |
| **团队级配额** | team-05: gpt tpm=150000；team-06: gpt-6.3-astra tpm=60000；team-13: gpt-6.3-astra rpm=1 | 部门级配额，防止单个团队打满上游额度 |
| **密钥级限流 + 并发** | key-024: rpm=4 / tpm=60000 / 并发 2；key-022: tpm=150000；key-038: rpm=1 | 最细一层控到个人，粒度覆盖 rpm / tpm / 并发三个维度 |
| **预算硬控** | 109 个 key 均有预算（\$20~\$80，周期 1d / 24h / 7d），超限自动停；软预算邮件告警 | 按天重置、超限自动断，不会月底爆账单 |
| **内容级护栏** | Guardrail `gpt63-input-100k-key-024`：GPT-6.3 输入超 10 万字符直接 block；经 Policy 只挂到单个 key | 防超长上下文打爆上游，用 Policy 精准投放而非全局误伤 |
| **路由隔离** | 66 个 key 的 `allowed_routes` 锁成 `["llm_api_routes"]`，进不了管理接口 | 业务 key 只能调推理接口，拿不到管理面权限 |
| **可观测** | Prometheus 指标 + Langfuse 追踪 + 飞书 SMTP 告警（建 key / 密钥轮换 / 软预算 / 超预算） | 指标、追踪、告警三件套都接了 |
| **成本可见** | 模型单价透明（Azure \$8 / \$40 per 1M），近 7 天 8.9B token 中 8.3B 为缓存读 | 单价透明 + prompt caching 双重压成本 |

**一句话总结亮点**：
> 限制分五层——部署级控上游容量、授权级控谁能用哪个模型、团队级控部门配额、密钥级控个人用量、内容级控单次请求体积。粒度从粗到细，出问题能定位到具体哪一层。

### 19.2 配了但实际没生效（别当亮点，被问到要坦白）

| 项 | 现状 | 面试怎么说 |
|---|---|---|
| **响应缓存** | 回调启用了 `cache`，但 Cache Settings 的 Redis URL/Host/Password/Username/DB 全空，近 7 天命中率 **0%** | 盘点出来的问题：回调开了但后端没配，白付一层开销。方案是补 Redis 或关掉回调 |
| **密钥 tpm 限制里的遗留值** | 92 个 key 限了 gpt-6.3-astra，但其中混有 `gpt-6-sol`、`gpt-5.6`、`gpt-5.6-terra`、`gpt-6-luna`、`gpt-6.2-sol`、`gpt-5.4`、`gpt-6-astra` 等已下线模型 | 配置卫生问题：模型下线了限制没清，需要巡检机制 |
| **3 个 key 的 JSON 嵌套写错** | `key-008`、`key-027`、`key-062` 的 `model_tpm_limit` 多嵌套一层，那条 gpt-5.4 = 100000 实际失效 | 典型的「限制写了但没生效」坑，靠巡检发现 |
| **Tool Policies** | 已发现 4,959 个工具，0 个被拦截，Input/Output Policy 全为 untrusted | 策略面尚未落地，属待建设项 |
| **31 个 key 从未使用** | 主要为 team-05 团队 2026-11 批量建的实习生 key（该团队 43 个 key 全挂在 `user-01@example.com` 一个内部用户下） | 密钥生命周期缺回收机制 |
| **6 个 0 值遗留预算 + 名为 `30$` 的预算 ID** | 2026-05-06 创建，max_budget=0.0；另有手工命名成 `30$` 的预算 ID | 迁移残留，配置卫生问题 |
| **3 个内部用户指向不存在的团队** | `user-12@example.com`、`user-17@example.com`、`user-15@example.com` 的 team_id 为 `team-legacy-id`，不在当前 14 个团队中，累计花费约 \$51 | 疑似已删除的 历史团队残留 |

### 19.3 完全没配的（短板，被问到就承认 + 给方案）

| 项 | 现状 | 被问到怎么答 |
|---|---|---|
| **Fallback** | 未配置，主模型失败只靠 2 次重试（allowed_fails=1、cooldown 30s） | 当前短板。方案：glm-5.3 ↔ glm-5.4 互为 fallback，Azure 侧配智谱兜底 |
| **全局并发 / 请求大小限制** | max_parallel_requests、max_request_size_mb、max_in_flight、global_max_parallel_requests 全空（仅 key-024 单 key 限并发 2） | 只有单 key 级并发控制，缺全局闸门 |
| **模型级预算** | 109 个 key 的 `model_max_budget` 全空 | 模型花超不拦，只能靠 key 总预算兜底 |
| **Access Groups** | 0 个，Model Access Group 全空 | 目前用团队白名单代替，未做访问组抽象 |
| **SSO / IP 白名单 / 多管理员** | SSO 未配置；`/fallback/login` 免 SSO 入口开放；Allowed IPs 无条目；仅 `admin-user` 一个管理员，且是全部 14 个团队的 admin | **慎讲**。若为本人维护 → 讲成「我盘点出的高优整改项」；若非本人搭建 → 讲成「我做过完整配置盘点并识别出这些风险」。不要当特性讲 |
| **日志合规** | 花费日志留存 7 天，且 Store Prompts in Spend Logs = on（提示词入库） | 涉及敏感内容需注意；建议按需关闭或调整留存期 |
| **Azure 单副本** | 智谱为 3 副本，Azure 侧仅 1 个部署 | Azure 侧高可用是待改进项 |
| **Organizations** | 企业版功能，未启用（页面提示需 license） | 未使用组织层级，团队为最上层组织单位 |
| **Provider Discounts / 加价 / Block Unpriced Models** | 均未配置 | 未做供应商折扣与加价策略 |

### 19.4 面试节奏三条建议

1. **先讲设计意图，再讲配置细节**。上来就说「配了 109 个 key」没有意义，先说清「为什么需要虚拟密钥 + 五层限制」。
2. **主动抛出 1~2 个问题**。例如「我盘点时发现响应缓存命中率 0%，原因是 Redis 连接没配」——这类比任何配置清单都更能体现能力。
3. **数字要能兜住**。被追问规模时能说出：近 7 天 96,195 请求、\$3,101.47、成功率 91.4%、平均延迟 9.8s、平均 \$0.0254/请求、8.9B token（其中 8.3B 为缓存读）；模型累计花费合计 \$3,534.92，109 个 key 的 Lifetime Spend 合计约 \$9,026.04。

---

## 二十、功能清单与配置位置（控制台 vs 配置文件）

### 20.1 配置来源怎么判定的（证据）

| 对象 | 证据 | 结论 |
|---|---|---|
| 13 条模型部署 | UI Created By = "Defined in config"；`/model/info` 的 `model_info.db_model` 全为 false | **配置文件**（服务端 `config.yaml`），控制台只读 |
| 虚拟密钥 / 团队 / 内部用户 / 预算 / Guardrail / Policy / MCP Server | 接口返回 `created_at` / `created_by` / `updated_at` / `updated_by`（如 budget 样例 created_at=2026-05-06T03:45:10Z） | **数据库**，控制台可增删改 |
| 全局策略（路由、回调、缓存、告警、日志留存） | `GET /config/yaml`（带 body）只返回占位 `{"hello":"world"}`，说明 DB 配置表里没有真实配置；`/get/ui_settings`、`/get/sso_settings` 返回的全是默认值（false / null） | 由**服务端 config.yaml** 提供，控制台对应页面主要是展示 |
| 配置文件原文 | `/config/yaml` GET 需 body 且只回占位；POST 返回 405（Method Not Allowed）；`/config/field/info` 需 `field_name` 且只接受模型级字段 | **未获取到**，属企业版能力 |

> 面试口径：**模型和上游凭证只能改服务器 config.yaml；人、团队、密钥、预算、护栏、策略、MCP 在控制台点、存数据库；路由/回调/缓存/告警/日志这类全局项也在服务端配置层，控制台基本只读。**

### 20.2 功能清单总表

#### A. 接入与模型

| 功能 | 干什么用 | 配置位置 | 当前状态 |
|---|---|---|---|
| 模型部署（model_list） | 定义对外模型名 → 上游真实模型 + api_base + 凭证 | **配置文件** | 13 条，7 个对外模型名，13/13 healthy |
| 上游凭证（api_key） | 网关代持上游账号，业务侧不可见 | **配置文件**（硬编码，接口返回掩码） | Azure / 智谱 / 火山三家 |
| 模型别名 | 同一上游部署挂多个对外名，做场景隔离 | **配置文件** | Azure 挂 `gpt` / `gpt-6.3-astra` / `codex-auto-review` |
| 副本与权重（weight） | 多副本负载均衡 | **配置文件** | 智谱 3 模型 × 3 副本，weight=15 |
| 部署级限流（rpm） | 控单个部署的吞吐 | **配置文件** | 仅 codex-auto-review rpm=2 |
| 模型单价 / 上下文 / 能力标签 | 计费与能力声明 | **配置文件**（部分来自内置模型库） | Azure \$8/\$40 per 1M；922K 上下文 |
| Model Group Alias | 模型组改名 | 控制台（Router Settings） | 空 `{}` |
| Model Access Group | 模型分组授权 | 控制台 | **0 个**，未使用 |
| Auto-Routers | 自动路由决策模型 | 控制台 | 未配置 |
| Pass-Through Endpoints | 透传上游原生接口 | 控制台 | 未配置 |
| LLM Credentials | 集中管理上游凭证 | 控制台 | 未使用（凭证写在配置里） |

#### B. 身份与授权

| 功能 | 干什么用 | 配置位置 | 当前状态 |
|---|---|---|---|
| 虚拟密钥（Virtual Keys） | 业务方唯一凭证，可单点吊销 | **控制台 / 数据库** | 109 个，全部 Active |
| 团队（Teams） | 组织单位，承载模型白名单与配额 | **控制台 / 数据库** | 14 个 |
| 内部用户（Internal Users） | 登录与归属 | **控制台 / 数据库** | 25 个，全为 `internal_user_viewer` |
| 模型 ↔ 团队授权（access_via_team_ids） | 谁能用哪个模型 | 由团队 models 字段推导（控制台） | 7~14 个团队不等 |
| 密钥模型范围（models） | 单 key 能调哪些模型 | **控制台 / 数据库** | 62 个 all-team-models、3 个 all-proxy-models、3 个白名单、41 个空 |
| allowed_routes | 限制 key 只能调推理接口 | **控制台 / 数据库** | 66 个锁成 `llm_api_routes`，43 个无限制 |
| key_type | 密钥类型 | **控制台 / 数据库** | 9 个 `llm_api`、42 个 `default`、58 个空 |
| Access Groups | 跨团队复用授权 | 控制台 | **0 个** |
| Organizations | 企业组织层级 | 控制台（需 license） | 未启用 |
| SSO | 单点登录 | 控制台（Admin Panel → SSO） | **未配置**，但 `/fallback/login` 开放 |
| SCIM | 用户自动同步 | 控制台（Admin Panel → SCIM） | Tenant URL 已生成，未创建 Token |
| Allowed IPs / UI Access Control | 后台 IP 白名单 | 控制台（Admin Panel → Security） | **无任何条目** |
| Hashicorp Vault / CyberArk Conjur | 外部密钥管理 | 控制台 | 未配置 |
| Plugins | 插件扩展 | 控制台 | 未注册 |

#### C. 配额与成本

| 功能 | 干什么用 | 配置位置 | 当前状态 |
|---|---|---|---|
| 密钥预算（max_budget + budget_duration） | 花超自动停 key | **控制台 / 数据库** | \$20~\$80，周期 1d/24h/7d；43 个跟随团队成员预算 |
| 预算对象（Budgets） | 预算模板复用 | **控制台 / 数据库** | 98 个（含 6 个 0 值遗留） |
| 团队级模型限流 | 部门配额 | **控制台 / 数据库**（团队 metadata） | team-05: gpt tpm=15万；team-06: gpt-6.3-astra tpm=6万；team-13: rpm=1 |
| 密钥级限流 | 个人配额 | **控制台 / 数据库** | 仅 3 个 key 有硬限流（见十七章） |
| 密钥级模型 TPM（metadata.model_tpm_limit） | 按模型分别限流 | **控制台 / 数据库** | 92 个 key 限了 gpt-6.3-astra |
| 团队成员预算 | 团队内个人预算 | **控制台 / 数据库** | 多数团队已配 `team-<名>-budget-*` |
| 软预算告警 | 快超预算时提前通知 | **控制台 / 数据库** | 已启用（邮件） |
| 模型级预算（model_max_budget） | 单模型花超拦截 | **控制台 / 数据库** | **全空**，未使用 |
| 全局并发 / 请求大小限制 | 保护网关自身 | **配置文件**（router/general settings） | **全空**，未设限 |
| Provider Discounts / 加价 | 供应商折扣与加价 | 控制台（Cost Tracking） | 未配置 |
| Block Unpriced Models | 拦截无定价模型 | 控制台（Cost Tracking） | 未勾选 |
| 定价计算器 | 试算成本 | 控制台 | 仅工具 |

#### D. 内容安全

| 功能 | 干什么用 | 配置位置 | 当前状态 |
|---|---|---|---|
| Guardrail（custom_code） | 请求前自定义校验 | **控制台 / 数据库** | 1 个：GPT-6.3 输入超 10 万字符 block |
| Policy | 把 Guardrail 精准投放到 key/团队/模型 | **控制台 / 数据库** | 1 个策略 + 1 条附件，只绑 `key-024` |
| Guardrails Monitor | 护栏命中统计 | 控制台 | 近 7 天评估 661 次、拦截 52 次、通过率 92.1% |
| Tool Policies | 工具调用输入输出管控 | 控制台 | 4,959 个工具，0 拦截，全 untrusted |
| 敏感数据路由 | 敏感内容转投指定模型 | **配置文件**（回调 `_PROXY_SensitiveDataRoutingHandler`） | 钩子已挂载，未见具体规则 |
| Store Prompts in Spend Logs | 提示词是否入库 | 控制台（Logging Settings） | **已开启** |

#### E. 路由与可靠性

| 功能 | 干什么用 | 配置位置 | 当前状态 |
|---|---|---|---|
| 路由策略 | 同一模型组内选副本 | **配置文件**（router_settings） | `simple-shuffle` |
| 重试（num_retries） | 失败重试 | **配置文件** | 2 次 |
| allowed_fails / cooldown_time | 副本熔断与冷却 | **配置文件** | 1 次 / 30 s |
| timeout | 请求超时 | **配置文件** | 6000 s |
| Fallbacks | 主模型失败自动切备用 | **配置文件**（router_settings） | **未配置**（`fallbacks: None`） |
| context_window_fallbacks / content_policy_fallbacks | 上下文超限 / 内容策略回退 | **配置文件** | 均为 None |
| max_fallbacks | 回退上限 | **配置文件** | 5（但无 fallback 列表） |
| Tag Filtering | 按 tag 过滤路由 | **配置文件** | 关闭 |
| Weighted Failover | 加权故障转移 | **配置文件** | 关闭 |
| Prompt Caching 自动注入 | 自动加 cache_control | **配置文件** | 关闭，TTL 空 |
| 部署亲和 / 加密内容亲和 | 会话粘性 | **配置文件**（回调） | 钩子已挂载 |
| 模型限流检查 | 部署级限流兜底 | **配置文件**（回调 `ModelRateLimitingCheck`） | 已挂载 |

#### F. 可观测与告警

| 功能 | 干什么用 | 配置位置 | 当前状态 |
|---|---|---|---|
| Prometheus | 指标采集 | **配置文件**（callbacks） | 已启用 |
| Langfuse | 提示词管理与追踪 | **配置文件**（callbacks） | 已启用 |
| SMTP 邮件告警 | 飞书邮件通知 | **配置文件**（smtp_email 回调）+ 控制台收件人 | 已启用，5 类事件开启 |
| session_age.handler | 会话时长统计 | **配置文件** | 已启用 |
| Service Logging | 服务日志 | **配置文件** | 已启用 |
| Shadow Eval | 影子评估 | **配置文件** | 已启用 |
| 花费日志留存 | 日志保留期 | 控制台（Logging Settings） | **7 天** |
| 告警阈值参数 | 异常/中断判定 | **配置文件**（alerting） | minor/major outage 5/10、异常倍数 3.0、基线 7 天、起报 \$10 |
| MS Teams Webhook | Teams 通知 | 控制台 | 空 |
| Telemetry | 遥测上报 | 控制台 | **关闭** |
| 响应缓存（Response Cache） | 相同请求命中缓存 | **配置文件**（cache 回调）+ 控制台连接信息 | 回调已启用但 **Redis 全空，命中率 0%** |
| Coordination Redis | 多实例协调 | 控制台 | 未配置（复用响应缓存连接，同样为空） |

#### G. 扩展能力

| 功能 | 干什么用 | 配置位置 | 当前状态 |
|---|---|---|---|
| MCP Server | 接入外部工具协议 | **控制台 / 数据库** | 3 个（智谱 zread / web_reader / web_search_prime） |
| MCP Toolsets / 访问组 | 工具打包与分组授权 | 控制台 | 均为 0 |
| MCP 客户端接入 | 业务侧调用 | — | `https://ai-gw.example.com/mcp`，Header `x-litellm-api-key: Bearer <虚拟密钥>` |
| Skills | 注册 Claude Code 技能 | 控制台 | 0 个 |
| Agents（A2A） | 智能体注册 | 控制台 | 0 个 |
| Memory | `/v1/memory` 记忆存储 | 控制台 | 0 条 |
| Prompts | 提示词模板 | 控制台 | 0 个 |
| Search Tools | 搜索 provider | 控制台 | 0 个 |
| Vector Stores | 向量库 | 控制台 | 未创建 |
| Workflow Runs | 工作流 | 控制台 | 0 条（已标记 deprecated） |
| Tag Management | 花费标签 | 控制台 | 仅动态 tag（`cache_key:*`、User-Agent），不控制任何模型 |
| AI Hub | 对外公开模型/Agent/MCP/Skill | 控制台 | 7 个模型全部 Public = No |

#### H. 平台管理

| 功能 | 干什么用 | 配置位置 | 当前状态 |
|---|---|---|---|
| UI Settings | 控制台行为开关（约 20 项） | **控制台 / 数据库**（`/get/ui_settings`） | 全部 false（关闭） |
| 用户横幅（Banner） | 发布公告 | 控制台 | 空，Severity=info |
| Moyai | 外部集成 | 控制台 | 未连接 |
| 管理员账号 | 后台管理权限 | 控制台 | 仅 `admin-user`，且是全部 14 个团队的 admin |
| Playground / API Reference | 调试与文档 | 控制台 | 仅工具页 |

### 20.3 三句话记住配置位置

1. **模型、上游凭证、路由策略、回调、缓存、告警阈值** → 只能改服务器 `config.yaml`，控制台只读。
2. **人、团队、密钥、预算、Guardrail、Policy、MCP Server、UI/SSO 设置** → 控制台点，存数据库，随时可改。
3. **判断方法**：接口返回里有 `created_at` / `created_by` 的就是数据库对象；模型 `db_model=false` + UI 标 "Defined in config" 的就是配置文件。

---

## 二十一、面试如何讲使用场景（总结）

> 本章是面试主线。前面十九章是"能说什么"，这一章是"怎么把配置讲成场景"。

### 21.1 一句话场景定位

> 我们内部有 14 个团队、约 100 多个密钥在用这个网关，主要场景是**研发编码辅助、代码评审机器人、教研内容生产、内部工具/Agent 接入**四类。它解决的核心问题是：三家上游模型（Azure / 智谱 / 火山）统一入口、按团队和密钥做配额与预算、异常和超支可管可控。

### 21.2 场景故事线（五段式，面试可直接套）

1. **谁在用**：14 个团队（team-11 / team-01 / team-10 / team-05 / team-08 / team-06 / team-04 / team-09 / team-12 等），25 个内部用户，109 个虚拟密钥。
2. **用来干什么**：主力是 Azure GPT-6.3-astra（编码与推理），智谱 GLM 系列做中文与长上下文，火山 DeepSeek 做低成本兜底；另有智谱 MCP 提供仓库检索、网页读取、联网搜索。
3. **怎么管控**：模型按团队白名单授权，团队级 TPM/RPM 配额，密钥级 rpm/tpm/并发 + 日预算，超长输入用 Guardrail 拦截。
4. **出问题怎么办**：Prometheus 指标 + Langfuse 追踪 + 飞书邮件告警（建 key、轮换、软预算、超预算）；key 泄漏可单点吊销，66 个 key 已锁成只能调推理接口。
5. **效果**：近 7 天 96,195 请求、成功率 91.4%、平均延迟 9.8s、花费约 \$3,101；8.9B token 中 8.3B 走缓存读，成本主要靠 prompt caching 压下来。

### 21.3 五个可展开的具体场景

| 场景 | 涉及配置 | 怎么讲 |
|---|---|---|
| **研发日常编码辅助** | team-11 / team-01 / team-10 / team-02 / team-07 团队；主力 `gpt-6.3-astra`；key 日预算 \$20~\$50 | 主力流量来自研发用编码助手，key 按人发、按天限预算，避免个人把额度打满 |
| **教研/产研实习生批量使用** | team-05 团队 43 个 key 全挂在 `user-01@example.com` 一个内部用户下，每人 \$20 日预算；该团队只允许 `gpt` / `gpt-6.3-astra` / `glm-5.4` 三个模型，且 gpt 限 tpm=15万 | 实习生批量开号，用"一个内部用户 + 多个 key"的方式做批量管理，模型范围收窄到三个防止乱用 |
| **代码评审机器人** | `codex-auto-review` 独立别名 + rpm=2；team-10 团队 `key-078` key 走 glm-5.3-flash / deepseek / glm-5.3 | 用别名把批量评审流量和在线交互流量隔离，评审限 rpm=2 防止挤占；机器人用低成本模型 |
| **内部工具 / Agent 接入** | team-04 团队的 `key-079`、`key-097` key；3 个智谱 MCP Server（zread / web_reader / web_search_prime） | 内部工具通过虚拟密钥接入，MCP 提供仓库检索、网页读取、联网搜索能力 |
| **限流实验** | `team-13` 团队：`all-proxy-models` + gpt-6.3-astra rpm=1，无密钥 | 专门用来验证限流行为，不影响生产团队 |

### 21.4 面试讲场景的模板（背这一段就够）

> 这个网关我们不是当"转发代理"用的，而是当**成本和权限的控制面**。
> 接入上，三家上游统一成 OpenAI 兼容接口，业务只拿虚拟密钥，凭证不外发。
> 管控上做了五层：部署级限流、团队级模型白名单、团队级 TPM/RPM 配额、密钥级 rpm/tpm/并发加日预算、内容级 Guardrail 拦超长输入。
> 场景上，研发编码辅助是主力流量，代码评审机器人用独立别名隔离，教研实习生用批量 key + 收窄模型范围。
> 可观测上，Prometheus + Langfuse + 飞书邮件告警三件套。
> 我盘点时也发现几个待改进项：响应缓存回调开了但 Redis 没配导致命中率 0%、没有配置 fallback、缺全局并发限制、Tool Policies 还没落地——这些是我下一步的优化计划。

### 21.5 场景相关数字弹药

| 指标 | 数值 |
|---|---|
| 模型部署 / 对外模型名 | 13 条 / 7 个 |
| 虚拟密钥 / 团队 / 内部用户 | 109 / 14 / 25 |
| 预算对象 | 98 个 |
| MCP Server | 3 个（智谱） |
| Guardrail / Policy | 1 个 / 1 条（只绑 1 个 key） |
| 近 7 天请求 / 花费 | 96,195 / \$3,101.47 |
| 近 7 天成功率 / 平均延迟 | 91.4% / 9.8s |
| 近 7 天 token | 8.9B（其中 8.3B 缓存读） |
| 平均单请求成本 | \$0.0254 |
| 模型累计花费 | \$3,534.92 |
| 109 个 key 累计花费 | 约 \$9,026.04 |
| 花费 Top 模型 | zai/glm-5.4 \$1,271.98、azure/gpt-6.3-astra \$1,239.07、volcengine deepseek \$344.57 |
| 花费 Top 团队（key 累计） | team-01 \$3,004.33、team-05 \$2,259.62、team-11 \$1,801.45 |
| 护栏近 7 天 | 评估 661 次、拦截 52 次、通过率 92.1% |

### 21.6 讲场景时的三个坑

1. **别把"配了"说成"用得好"**。缓存、Tool Policies、模型级预算都是"配了但没生效/没用"，被追问要坦白。
2. **安全项当成风险讲，不当成能力讲**。SSO 未配 + fallback login 开放 + 无 IP 白名单 + 单管理员，是"我盘点出的整改项"，不是亮点。
3. **数字要能对上**。109 个 key、14 个团队、\$3,101/7 天、91.4% 成功率——这些是硬数据，说错一个就会被追问到底。
