# 新旧运行时 Parity 清单（P0/P1）

> 目的：把“100% 功能等价”变成可逐项勾选的验收分母。  
> 历史模式（P0/P1 期）：旧 = 主仓直接调用 `chat.Engine` + `llm/server` 编排；过渡 = `agent.Chat` + `chatadapter.Runner` 驱动同一个 `chat.Engine`。  
> **P4.2 后（2026-11-26）**：`chat.Engine` 与 `chatadapter`/`parity` 已删除，生产唯一执行器 = `agent.Chat` + `internal/run`（主仓 `runAgentLoop` → `agentTurn`）。本文中凡出现 `chatadapter`/`parity` 的步骤与测试命令均为历史记录，不再可执行。  
> **2026-12-05（flow 接入收口）**：`internal/run` 已删除；生产唯一执行器 = `agent.Chat` + 主仓 `flowrun`（每 turn 一个 Flow Driver，工具是 ToolFlow 子流程）。`runpub` 仅保留中立方言类型/常量。本文中 `internal/run`/`runpub.NewInternalRunner` 的描述均为历史记录。
> 判定 = 语义等价（最终消息/工具顺序/LLM 请求/终止状态/持久化一致；事件允许超集）。

## 判定与归一化

- canonical trace：LLM 请求序列、工具调用与回执顺序、inbox 消费/丢弃、turn 状态、最终消息、finish、usage。
- 归一化：ID、时间、新层新增事件（`chat_busy/idle`、`state_changed` 等）不参与差异；旧事件必须齐全且顺序一致。
- 未列入白名单的差异 = 回归，阻断切换。

## P0（切换前必须 100%）

| ID | 行为 | 旧证据 | 新证据 | 状态 |
|---|---|---|---|---|
| F-SEND-01 | 单条用户消息 → 最终 assistant，不重复 user | `TestEngineSingleStep`、`TestEngineTurnText` | `TestParitySingleStepText` | 已覆盖 |
| F-STEP-01 | 多 step / 工具循环 | `TestEngineToolLoop`、`TestEngineTurnSyncTool` | `TestParityToolLoop` | 已覆盖 |
| F-TOOL-01 | 同步工具调用、结果回填、顺序 | `TestEngineToolLoop` | `TestParityToolLoop` | 已覆盖 |
| F-TOOL-02 | 异步 pending：占位、held result、后发先至 | `TestEnginePendingResult`、`TestEnginePendingPlaceholderAndHeldResult` | `TestParityPendingToolResult`、`TestParityPendingPlaceholder`、`TestParityMultiAsyncHeldResult` | 已覆盖 |
| F-TOOL-03 | pending 无 inbox 旧行为 / 取消前回执 | `TestEnginePendingNoInboxKeepsOldBehavior`、`TestEnginePendingCancelBeforeResult` | 设计差异：新 Chat 恒注入 Input；取消前回执由 pending parity 覆盖 | 已说明 |
| F-INSERT-01 | 插话帧 LIFO、续接说明 | `TestEngineInsertFrame` | `TestParityNestedInsertLIFO` | 已覆盖 |
| F-INSERT-02 | 最大插入深度 | `TestEngineInsertMaxDepthLimit`、`TestEngineInsertDepthLimit` | 引擎内部（`chat.Engine` 委托），未单独差分 | 委托 |
| F-INSERT-03 | 空插话/非 insert 忽略 | `TestEngineInsertEmptyAndNonInsertIgnored` | `TestParityEmptyInsertIgnored`、`TestInboxBridgeStopIgnored` | 已覆盖 |
| F-INSERT-04 | pending 期间插话再回执 | `TestEnginePendingInsertThenResult`、`TestEngineNestedInsertPendingResult` | `TestParityInsertDuringPendingTool` | 已覆盖（单层） |
| F-STOP-01 | 取消/中断、部分文本保留 | `TestEngineInterruptedWithPartialText`、`TestEngineTurnCancel` | `TestParityStopImmediate`、`TestParityStopPartialText` | 已覆盖 |
| F-STOP-02 | pending 无输入停止 | `TestEnginePendingStopsWithoutInput`、`TestEnginePendingIndefiniteWaitUntilCancel` | `TestAgentPendingToolIsInterruptible`（StopImmediate）；无输入等待未差分 | 部分 |
| F-CONT-01 | 自动续写：一次/关闭/宽限 | `TestEngineAutoContinueOnce`、`TestEngineAutoContinueDisabled`、`TestEngineAutoContinueSingleGraceTimer` | `TestParityAutoContinue`（一次+宽限） | 已覆盖（基础） |
| F-CONT-02 | 插话取消自动续写 | `TestEngineAutoContinueCancelledByInsert` | `TestParityAutoContinueCancelledByInsert` | 已覆盖 |
| F-RETRY-01 | 报文重试事件 | `TestEngineRetryEvent` | `TestLLMRetryEmitsStepRetrying`（adapter 映射） | 已覆盖（映射） |
| F-ERR-01 | LLM 错误 / 无 done / 空回复 | `TestEngineLLMError`、`TestEngineStreamWithoutDone`、`TestEngineTurnEmptyReply` | `TestParityLLMError`、`TestParityStreamWithoutDone`、`TestParityEmptyReply` | 已覆盖 |
| F-MAX-01 | max steps 收口 | `TestEngineMaxSteps` | `TestParityMaxSteps` | 已覆盖 |
| F-STATE-01 | 终态只收口一次、迟到事件不翻转 | `TestRuntimeFinishOnlyOnce`、`TestTurnStateTerminal*` | `TestLateTurnEventsAfterCompletionIgnored`、adapter 终态去重、核心 `state_test` | 已覆盖（进程内） |
| F-HOOK-01 | lifecycle 顺序/drop/fail policy | `TestLifecycleOrder`、`TestLifecycleDropStopsChain`、`TestLifecycleFailPolicy` | `TestParityLifecycleOrder`、`TestParityLifecycleDropTool`、`TestParityLifecycleFailClosed` | 已覆盖 |
| F-PERSIST-01 | 消息落库、placeholder 幂等 | `TestEnginePendingPlaceholderPersisted`、`TestEngineTurnStoreSavePendingTool*` | `TestParityPendingPlaceholder`（消息顺序）；resume 保留 interrupted turn 的 Inflight；结果重放未做 | 部分（P1 对账） |
| F-CHAT-01 | 新 Chat 层：Send 有序、结果不重复 | `chat_e2e_test.go` | `TestQueuedSendsBecomeSequentialTurns` 等 | 已覆盖 |
| F-INBOX-01 | inbox add/list（pending 视图，按 created_at） | `TestInbox*`、`inboxList` | `TestInboxCRUDUpdateDiscardList`、`InboxList` | 已覆盖 |
| F-INBOX-02 | discard：仅 pending 可撤回；consumed 拒绝 | `TestInboxDiscardBeforeConsume`、`TestInboxDiscardConsumedRejected` | `TestInboxCRUDUpdateDiscardList`（仅 queued/blocked 可丢） | 已覆盖 |
| F-INBOX-03 | promote/revert：next_turn ↔ insert 意向切换 | `TestInboxPromoteNextTurn`、`TestInboxRevertIntent` | `TestInboxPromoteFlushesWhenInterruptible`、`TestInboxPromoteBlocksThenRevert` | 已覆盖 |
| F-INBOX-04 | 内容修改/同轮合并（只保留最后一条） | `TestInboxMergeNextTurn`、`inboxUpdate(content)` | `TestInboxCRUDUpdateDiscardList`（覆盖正文）、`TestQueuedSendsMergeIntoNextTurn`（多条 next_turn 合并一轮） | 已覆盖 |
| F-INBOX-05 | blocked → 安全点 unblock；批量跳过 discarded | `TestInboxNextTurnBatchSkipsDiscarded`、`TestInboxBatchInsertMerged` | blocked/unblocked 已覆盖；批量已由 `chat.Engine` 处理，未逐项 diff | 部分 |
| F-INBOX-06 | 取消/停止不丢输入：Requeue/claim 幂等 | `TestInboxCancelGlobal`、`TestInboxDuplicateReportIdempotent`、旧 Inbox 测试 | `TestInboxDuplicateSendIdempotent`、`TestResumeRequeuesDeliveredButUnackedInbox` | 已覆盖（进程内 + 快照恢复） |
| F-RESUME-01 | resume：恢复 messages/turns/inbox；未完成轮标 interrupted；不自动跑；ephemeral gone | `TestEngineTurnRecovery*`、`TestInboxLazyRestoreOnlyDurable` | `TestResumeDiskChatFromStore`、`TestResumeUnfinishedTurnAndInbox`、`TestResumeDeletedMemoryChatIsEphemeralGone`、`TestResumeRequeuesDeliveredButUnackedInbox` | 已覆盖（基础） |

## P1（逐步接管编排层）

| ID | 行为 | 旧证据 | 新证据 | 状态 |
|---|---|---|---|---|
| F-ASK-01 | ask 创建/超时/超时自动答复/跨轮存活/恢复 | `TestEngineTurnAsk*`、`TestAsk*`、`handler_ask.go` `expireAsk` | `TestAskRunnerReportAnswerResumesTurn`、`TestAskAnswerAfterTurnEndsStartsNextTurn`、`TestAskTimeoutExpiresAndResumesTurn`、`TestAskTimeoutAutoAnswerStartsNextTurn`、`TestOpenAskAutoAnswerTimeout`、`TestAskAnswerAfterTimeoutIgnored`、`TestAskCancelResumesTurn`、`TestAskUserEventMapsToTurnUpdateAsk`、`TestAskEventAutoAnswerMaps`、`TestAgentAnswerAskRoutesByID` | 已覆盖（答案按生产语义作为后续用户消息；tool-result 只放历史占位）。超时自动答复已支持：`AskState.AutoAnswer` / `WithAskAutoAnswer` / `TurnUpdate.AskAutoAnswer`，到期后等待调用收到的仍是**失败**回执（`IsError=true`，内容为 `askTimeoutHistoryResult` 占位文案，不是 JSON state），Ask 落 expired 且 `Answer=AutoAnswer`，自动答复经 `queue_only` 作为后续用户消息投递（turn 结束/无活跃轮时起下一轮）。空 `AutoAnswer` 保持旧边界：`{"ok":false,"state":"expired"}` 失败回执、无自动用户消息、不起第二轮；expired 后的迟到回答被拒绝。`AskInfo.AutoAnswer` 由宿主经 `AskEvent` 回调提供，适配层不解析 ask 工具的 recommended。边界：恢复（resume）时窗口已过的 pending Ask 直接标 expired，不补投 AutoAnswer（仅定时器路径自动答复）；超时回执投递遇通道满仍落 expired 并排队自动答复，只记日志 |
| F-TASK-01 | tasktree 建/派发/取消级联 | `handler_task.go`、`task` 插件测试 | `TestAgentSubmitTaskResultRoutesByID`、`TestAgentCancelTaskRoutesByID` | 宿主工具层拥有 tasktree；运行时投影/取消已覆盖 |
| F-TASK-02 | `task_status` 非阻塞等待 + 三源唤醒（task_done / insert / poll_after 到期） | task 插件 `statusOne` 阻塞轮询 | `TestTaskWaitRunningBecomesPending`、`TestTaskWaitPollAfterSetsDeadline`、`TestAgentTaskStatusWaitsAndResumes`（adapter 接线）；`TestTaskPollUntilDone`、`TestTaskPollMissingSynthesizesTaskLost`、`TestTaskPollErrorSettlesTask`、`TestTaskPollCancelStopsTimers`、`TestTaskPollNoPollerKeepsLegacy`（core poll timer + task_lost 合成） | 已覆盖（`Config.TaskPoller`/`TaskPollInterval` + `poll_after` → `Wait.Deadline`；查询丢失合成 `TASK_LOST` 并收口等待调用，不留悬空 tool_call） |
| F-TASK-03 | Task 状态投影 + TaskCancel | 旧任务层 cancel | `TestAgentTaskStatusWaitsAndResumes`、`TestAgentTaskCancelResumesTurn`、`TestTaskReassignedOnMemberRemoval` | 已覆盖（进程内） |
| F-GROUP-01 | 群聊调度、发言仲裁、任务转移 | `groupchat_sched_test.go`、`groupchat_test.go` | `TestAddParticipantAppendsHandoffMessage`、`TestRemoveParticipantNotifiesBoard`、`TestTaskReassignedOnMemberRemoval`、`TestTaskCancelledWhenLastMemberRemoved` | 已覆盖（交接/通知/任务转移） |
| F-GROUP-02 | 发言者选择与轮次归属 | 旧 GroupPolicy | `TestGroupRoundRobinSelectsNextSpeaker`、`TestGroupMentionSelectsSpeaker`、`TestMemberBusyDuringGroupTurn` | 已覆盖 |
| F-CTX-01 | 上下文组装/压缩/阈值 | `assemble_test.go`、`assembly_test.go`、`compress_test.go` | `TestContextBuilderReceivesActorAndBuildsPrompt`、`TestContextBuilderErrorFailsTurnWithoutLLM`、`TestToChatMessagesExported` | 宿主注入 `ContextBuilder`（组装/压缩）；运行时只透传，压缩归宿主 |
| F-AGENT-01 | agent/scenario/LLM 解析与白名单 | `agent_*_test.go`、`llm_routing_test.go` | `TestLLMForRoutesByActor`、`TestLLMForNilFallsBack` | 宿主注入 `LLMFor`（按本轮 Actor 路由）；运行时只透传；scenario 不进入运行时，Actor 由 Chat 冻结 |
| F-ASYNC-01 | 工具异步四模式、detach/cancel | `gateway/async*_test.go`、`cancelturn_test.go` | `TestAgentPendingToolIsInterruptible`、`TestAgentSubmitToolResultResumesPending`、`TestToolDetachThenResultSettles`、`TestToolInvokerForwardsCancelDetach` | 已覆盖（pending/detach/cancel 投影与续轮；四模式策略与真实执行解绑归宿主） |
| F-IMG-01 | 图片/vision 回退 | `llm_images_test.go` | 无（运行时契约不含图片分块） | 宿主职责：`ContextBuilder`/`LLMFor` 在 LLM 路由层处理 vision 回退；P1 不进入运行时 |
| F-RECOVER-02 | 高级恢复：悬空 tool_call 对账 / pending result / inbox 懒加载 | `engine_turn_recovery*`、`TestInboxLazyRestoreOnlyDurable` | `TestResumeReconcilesDanglingToolCall`、`TestResumeReconcilePendingToolNotStarted`、`TestResumePendingResultWithoutMessageBackfills`、`TestResumeInboxLazyRestore` | 已覆盖（core） |

## P2（Store：事件日志 + 快照 + pending writes + schema）

| ID | 行为 | 旧证据 | 新证据 | 状态 |
|---|---|---|---|---|
| F-STORE-01 | 快照 schema 版本：`SaveSnapshot` 0 值归一为当前版本；高于 `SnapshotSchemaVersion` 返回 `ErrSchemaUnsupported` 且事务不提交；`LoadChat`/`LoadedChat` 带版本 | 无（新增契约；附录 B `snapshots`） | `TestSnapshotSchemaVersion` | 已覆盖 |
| F-STORE-02 | pending writes 派生投影：未 settle 的等待工具 / pending|running 任务 / pending ask → `Snapshot.Pending`；终态（settled/cancelled/done/expired）消失；排序稳定为 Kind→ID | 无（新增投影；§5.8、附录 B `pending_writes`） | `TestSnapshotPendingProjection`、`TestSnapshotPendingClears` | 已覆盖 |
| F-STORE-03 | Pending 深拷贝隔离：Store、`LoadChat`、`Chat.Snapshot()`、`cloneSnapshot` 均不与调用方共享 Pending/Payload | 无 | `TestSnapshotPendingCloneIsolation` | 已覆盖 |
| F-STORE-04 | 恢复后由权威状态重新投影 Pending；resume 对账 settle 悬空调用后 Pending 清空 | `TestEngineTurnRecovery*`（旧恢复语义） | `TestResumeRebuildsPendingProjection` | 已覆盖（P2-A 投影/版本；事件回放属 P2-B） |
| F-STORE-05 | durable mailbox：`Store` 额外实现可选 `CommandStore` 时，对外命令在入 mailbox 前写 `CommandRecord`（splice 行），loop 处理完删除；resume 按 append 顺序重放（at-least-once + 命令幂等）；内部命令（turn_done/turn_update/task_poll/task_poll_done/ask_timeout）不落日志；编码/Append 失败返回 `store_failure` 且不入队；Delete 清空命令日志；未实现 `CommandStore` 的 Store 自动关闭该能力 | 无（新增契约；§5.1 入队即持久化、G13/B13） | `TestCommandEncodeDecodeRoundTrip`、`TestEncodeCommandInternalIsNotDurable`、`TestMemoryStoreCommandLog`、`TestResumeReplaysAcceptedSend`、`TestResumeReplaySendDuplicateDoesNotDoubleRun`、`TestEnqueueStoreFailureRejectsWithoutMailbox`、`TestDurableDisabledForPlainStore`、`TestDeleteClearsCommandLog` | 已覆盖 |
| F-STORE-06 | 事件保留 / 压缩（G2）：自动保留最近 N 条（`MemoryStore`/`agentstore` 的 `WithEventRetention(n)`，在 `AppendEvents` 同事务内裁剪、不裁新事件、`SaveSnapshot` 不触发裁剪）+ 显式 `PruneEvents(ctx,scope,chatID,uptoSeq)`（可选接口 `EventPruner`，删除 seq<=upto；upto>=revision 截到 revision；幂等）；**Seq/revision 永不回退/不重编号**，prune 只动事件日志，快照是恢复锚点（事件可为空），resume/fork 只依赖快照 | 无（新增契约；§5.8、§7 G2、附录 B `events`/`snapshots`） | core：`TestMemoryStorePruneEventsKeepsRevisionAndSnapshot`、`TestMemoryStoreEventRetentionOption`、`TestPruneEventsThenResumeAndFork`、`TestPruneUptoBeyondRevision`；主仓 bbolt 适配器：`TestBoltPruneEventsKeepsRevisionAndSnapshot`、`TestBoltEventRetentionOption`、`TestBoltPruneThenResumeAndFork`、`TestConcurrentAppendWithRetention` | 已覆盖（Memory + 主仓 bbolt 适配器均已验证） |
| F-STORE-07 | 快照 schema 版本 + migration（G3）：`SnapshotMigration`/`MigrateSnapshot` 从 `SchemaVersion` 逐级升到当前（纯内存、幂等、nil 快照报错不 panic）；**读路径**（`MemoryStore` 深拷贝后、bbolt `LoadChat` 解码后）把旧版本（0）迁到当前；高于当前 → `ErrSchemaUnsupported`；缺迁移 → `ErrSchemaMigration`（不静默）；**写路径** `SaveSnapshot` 保持 0 归一当前、高版本拒绝；bbolt 迁移结果在写事务里回写 meta（`schema_version` + snapshot wire），下次读不再迁移 | 无（新增契约；§5.8、§7 G3、附录 B `snapshots`） | core：`TestMigrateSnapshotNoopAndHighVersion`、`TestMigrateSnapshotMissingMigration`、`TestMigrateSnapshotCustomChain`、`TestMemoryStoreLoadMigratesLegacySnapshot`；主仓 bbolt：`TestBoltLoadMigratesLegacySnapshot`、`TestBoltLoadRejectsFutureSchema` | 已覆盖（Memory 读迁移 + bbolt 读迁移/写回/未来版本拒绝） |
| F-STORE-08 | 产物版本化（G10）：`PutArtifact(name, uri, opts...)` 走 mailbox 命令 `artifact_put`（可选 `WithArtifactSize/SHA256/Meta`）；**同名每次 Put 版本 +1（首次 1）**，只保留最新版本；事件只发 `artifact_delta`（`name/version/op=put/uri/prev_uri/size/sha256`，**不塞正文、不追加聊天消息**）；`Snapshot.Artifacts` 按 Name 排序投影、`ChatState.Artifacts` 计数；Store 经整份 Snapshot JSON 自动持久化（bbolt `snapshotWire` 内嵌 Snapshot，无需手工字段清单）；resume 重建 map、fork 深拷贝 artifacts（两侧独立）；durable mailbox 覆盖 `artifact_put` encode/decode/重放；空 name/uri 在 loop 内以 `CodeInvalid` 拒绝；Archive/Delete 不影响 artifacts | 无（新增契约；§7 G10、附录 B `artifacts`、附录 C `artifact_delta`） | core：`TestPutArtifactVersionsAndSnapshot`、`TestArtifactDeltaEvents`、`TestArtifactResumeAndFork`、`TestArtifactDurableReplay`、`TestArtifactPutRejectsEmpty`、`TestCommandEncodeDecodeRoundTrip`（artifact-put）；主仓 bbolt：`TestBoltArtifactSnapshotRoundTrip` | 已覆盖（版本/事件/恢复/fork/durable/bbolt codec） |
| F-STORE-09 | 组件行持久化（schema v2）：稳态每命令只写变化分量（messages 追加、turn/step/request upsert、asks/tasks/artifacts 按 ID、meta-only 快照），不再重写全量快照；可选 `DeltaTx`，未实现时回退 `SaveSnapshot`；`LoadChat` 由组件行组装完整 `Snapshot`；旧库（v0/v1）读时懒迁移为组件行；`SnapshotSchemaVersion=2`，旧二进制读新库返回 `ErrSchemaUnsupported`（降级需恢复备份）；loop 收尾先停命令日志清除 goroutine 并 flush，避免 Shutdown 后重放重复轮 | 无（新增契约；schema v2） | `TestSnapshotDeltaRoundTrip`、`TestSnapshotDeltaWriteAmplification`、`TestCommitSnapshotDeltaRollback`、`TestPersistedStateAssembly`、`TestStartupCheckpointIsSingleTx`、`TestSnapshotTurnCacheMatchesFullBuild`、`TestBoltComponentDeltaRoundTrip`、`TestBoltDeltaBootstrapsLegacySnapshot`、`TestBoltLoadMigratesLegacySnapshot`、`TestBoltLoadRejectsFutureSchema` | 已覆盖 |

### P2-G2 事件保留 / 压缩（M-P2.2）

- **自动保留最近 N 条**：`agent.NewMemoryStore(agent.WithEventRetention(n))`、`agentstore.Open(root, agentstore.WithEventRetention(n))`。
  裁剪发生在 `AppendEvents` 的同一事务（Memory = staged 记录，bbolt = 同一 `db.Update`）内：新事件写入后若超过 n，按 seq
  删除最旧的，保留最后 n 条（**本事务刚 append 的新事件永不被裁掉**）。裁剪不依赖同事务将来的 `SaveSnapshot`：被裁掉的
  前缀总已被之前事务提交的快照覆盖（生产路径 `Chat.emit` 每个事件都同事务写快照）。`n<=0`/无选项 = 无限保留（历史行为）；
  `SaveSnapshot` 不触发裁剪（避免时序竞态）。
- **显式 `PruneEvents`**：新增可选接口 `agent.EventPruner`（不并入 `Store`/`Tx`，与 `CommandStore` 同样的渐进扩展方式）。
  `uptoSeq` 是闭区间上界，删除 `seq<=uptoSeq`；`uptoSeq>=revision` 合法（按 revision 截断，事件日志可为空，只靠快照）；
  重复 prune 幂等（返回 0）；chat 不存在 → `ErrStoreNotFound`。只动事件日志：meta（revision）、快照、inbox、turns、命令日志不变。
- **Seq/revision 语义**：prune 不重编号、不回退；`Tx.Revision()` 仍读 meta revision；prune 后新事件继续从 revision+1 分配；
  resume/fork 只读快照，因此 prune 到底也能正常恢复与派生新 chat。
- **主仓 bbolt 适配器**：删除按 20 位零填充 seq 键的字节序进行，`PruneEvents` 用 `openExisting` + `db.Update`（只删
  `agent_events` 桶，不写 meta）；`Close`/`Open` 重开后窗口持久化、快照仍在。并发用例覆盖不同 chat 并行 + 同 chat 由 bbolt
  串行（事件条数稳定、seq 连续、无 race）。

#### P2-G2 附带修复：Resume 后 Fork 误报 `ErrChatNotFound`

`Agent.ResumeChat` 成功时只登记 `a.chats`，未登记 `a.meta`；`ForkChat` 依赖 `a.meta`（scope/storage/targets），因此
同进程「Resume 后再 Fork」会误报 `ErrChatNotFound`。现改为 Resume 成功时同时登记 meta，`TestPruneEventsThenResumeAndFork`
（core）与 `TestBoltPruneThenResumeAndFork`（bbolt）覆盖该路径。

回跑命令（2026-11-25）：

```text
cd agent/src && gofmt -w retention_test.go agent.go && go vet ./... && go test -count=1 -race ./...
cd agent/src && go test -count=3 -race -run 'TestMemoryStorePruneEvents|TestMemoryStoreEventRetention|TestPruneEventsThenResumeAndFork|TestPruneUptoBeyondRevision' .
cd src/lib/data && gofmt -w agentstore/*.go && go vet ./... && go test -count=1 -race ./agentstore/...
cd src/lib/data && go test -count=3 -race -run 'TestBoltPruneEvents|TestBoltEventRetention|TestBoltPruneThenResumeAndFork|TestConcurrentAppendWithRetention' ./agentstore/
cd agent/chatadapter/src && go test -count=1 -race ./...
cd agent/parity/src && go test -count=1 -race ./...
```

### P2-G3 快照 schema 版本 + migration（M-P2.3）

从第一天就有版本 + 迁移框架；当前版本 `SnapshotSchemaVersion == 1`。

**API（agent 核心，`store.go`）**

- `type SnapshotMigration func(s *Snapshot) error`：把 from 版本就地升级到 from+1；纯内存转换，不依赖网络/Store，
  不得改变已提交历史语义（只补字段/规范化）；对 nil 快照返回 error，不 panic。
- `MigrateSnapshot(s, migrations)`：从 `s.SchemaVersion` 逐级升到当前；等于当前 = no-op（**幂等**，不重复执行迁移）；
  高于当前 → `ErrSchemaUnsupported`；缺迁移（含 nil 函数）→ `ErrSchemaMigration`（**不静默**）；`migrations == nil`
  用 `DefaultSnapshotMigrations`；成功后 `s.SchemaVersion == SnapshotSchemaVersion`。
- `DefaultSnapshotMigrations`：内置只读表，当前只有 `0 → 1`（仅把 `SchemaVersion` 置 1）。

**读 / 写语义**

- 读（`MemoryStore.LoadChat`）：先深拷贝记录，再对副本调 `MigrateSnapshot`；失败返回错误，内部记录不被就地改动；
  `LoadedChat.SchemaVersion` 与 `Snapshot.SchemaVersion` 均为当前版本。
- 读（`agentstore.LoadChat`）：读 `meta.schema_version`（缺失/0 视为 0）；高于当前 → `ErrSchemaUnsupported`
  （只读事务，不创建/不改写任何内容）；低于当前 → 解码后对快照调 `MigrateSnapshot`（快照 payload 自身版本为迁移起点）；
  **写回**：迁移结果在独立写事务写回 meta（`schema_version` + snapshot wire），下次 Load 不再迁移；写回前重读 meta
  比对 revision/快照字节，被并发改动则放弃写回（本次仍返回已迁移的一致视图）；写回失败整体报错。
- 写（`SaveSnapshot`，Memory / bbolt）：行为不变——0 归一当前、> 当前拒绝（`ErrSchemaUnsupported`，事务不提交）；
  迁移后的快照写回当前版本。`Store`/`Tx` 接口无变化。

**验收（2026-11-25）**

- core：`TestMigrateSnapshotNoopAndHighVersion`（当前 no-op、未来拒绝）、`TestMigrateSnapshotMissingMigration`
  （空迁移表 → `ErrSchemaMigration`、nil 快照 → error）、`TestMigrateSnapshotCustomChain`（自定义迁移只执行一次、
  版本推进、重复调用不重复执行）、`TestMemoryStoreLoadMigratesLegacySnapshot`（v0 记录 → 读时迁移、字段保留、
  内部记录不变、未来版本拒绝）。
- 主仓 bbolt：`TestBoltLoadMigratesLegacySnapshot`（手写 meta `schema_version "0"` + v0 snapshot wire → 读回当前版本、
  meta 写回 `"1"`、二次 Load 字节稳定；无快照的旧 meta 也只补版本）、`TestBoltLoadRejectsFutureSchema`
  （meta `"2"` → `ErrSchemaUnsupported`，meta 行逐字段不变）。
- 既有 schema 测试保持绿：core `TestSnapshotSchemaVersion`、bbolt `TestOpenLoadMissingAndSchema`。

回跑命令：

```text
cd agent/src && gofmt -w store.go memory_store.go migration_test.go && go vet ./... && go test -count=1 -race ./...
cd agent/src && go test -count=3 -race -run 'TestMigrateSnapshot|TestMemoryStoreLoadMigratesLegacySnapshot' .
cd src/lib/data && gofmt -w agentstore/*.go && go vet ./... && go test -count=1 -race ./agentstore/...
cd src/lib/data && go test -count=3 -race -run 'TestBoltLoadMigratesLegacySnapshot|TestBoltLoadRejectsFutureSchema' ./agentstore/
cd agent/chatadapter/src && go test -count=1 -race ./...
cd agent/parity/src && go test -count=1 -race ./...
```

### P2-E 验收（conformance / 并发 / 长事件流）

新增两个 conformance 文件，只做验收断言，不改生产语义：

- `agent/src/conformance_test.go`（只依赖 `MemoryStore` + core）
  - `TestConformanceEventLogInvariants`：5 轮后事件 Seq 从 1 严格连续、最后 Seq == `LoadedChat.Revision` == `Snapshot.Revision`，关键事件齐全；重复 build 快照不改 Store。
  - `TestConformanceRestartResumeEquivalence`：2 轮正常 + 1 轮工具等待（提交首个回执后再挂第二个等待，含 task/ask）+ 1 条 queued inbox；Shutdown 后同一 Store 新 Agent `ResumeChat`：未完成轮 `interrupted`、queued inbox 保留、tasks(running→error/turn_interrupted)、asks(→cancelled)、悬空调用对账补回执、Pending 为空且与权威状态一致、runner 不被自动调用；再 Send 后 queued 消息随下一轮消费。
  - `TestConformanceForkIndependence`：2 轮后 `ForkChat`（TurnID + MessageIndex），fork 再跑 1 轮；原 Chat 快照/revision 不变，同 Store 两个 chatID 的 `LoadChat` 互不污染，fork 事件从 `chat_forked` seq 1 起。
  - `TestConformanceMultiChatIsolation`：10 个 Chat 并发各 3 轮；每个 Chat 只见自己的消息，各自事件 Seq 独立从 1 连续，Store 按 scope/chat 隔离（异 scope 返回 `ErrStoreNotFound`）。
  - `TestConformanceMailboxBackpressure`：`MailboxSize=1` + 阻塞 runner，并发灌入直到 `Accepted=false/CodeQueueFull`；释放后 drain 不 panic/死锁，终态 idle，被拒命令不落 inbox/消息，已接受命令全部落地。
  - `TestConformanceLongEventStream`：100 轮 noop（本机 <1s）；Store 事件数 ≥300、Seq 无空洞、`Revision` 对齐最后 Seq；`SubscribeFrom(1)` 的 ring replay 实际交付 Seq 严格单调无重复。
  - `TestConformanceSnapshotDeepCopy`：修改 Messages/Turns/Inflight/Tasks/Asks/Inbox/Pending/Chat.Members 的副本不影响 Store 与下一次 `Snapshot()`；8 readers + 1 writer 并发 100ms 无 race/panic。
- `agent/chatadapter/src/conformance_test.go`（真实 `chat.Engine` + `MemoryStore`）
  - `TestAdapterConformanceToolLoopAndInsert`：tool_call → 等待期 insert 帧 → 工具回执 → final；断言完整消息顺序、插话只落一次、3 个 LLM step、收口后 idle。
  - `TestAdapterConformanceTaskPollUntilDone`：`task_status` 返回 `running/poll_after=10ms`；`agent.Config.TaskPoller` 前两次 running、第三次 done；断言自动轮询到 done、turn complete、task done、事件含 `tool_call_waiting`/`tool_call_ended`/`task_updated`，终态后不再轮询。
  - `TestAdapterConformanceTwentySequentialTurns`：同一 Chat 连续 20 轮；20 turn、40 条消息、Store revision 严格单调、事件 Seq 连续。

回跑命令（2026-11-25 全绿）：

```text
cd agent/src && gofmt -w conformance_test.go && go vet ./... && go test -count=1 -race ./...
cd agent/chatadapter/src && gofmt -w conformance_test.go && go vet ./... && go test -count=1 -race ./...
cd agent/parity/src && go test -count=1 -race ./...
# 新增用例稳定性（100 轮/并发用例不跑 count=5）
cd agent/src && go test -count=3 -race -run 'TestConformance' .
cd agent/chatadapter/src && go test -count=3 -race -run 'TestAdapterConformance' .
```

#### P2-E 暴露并修复的 bug（快照深拷贝不完整）

`TestConformanceSnapshotDeepCopy` 首次运行失败：修改 `Snapshot().Messages[0].ToolCalls[0].Arguments` 会写穿到底层
字节，导致下一次快照变成非法 JSON；`Tasks` 元素的修改也会写穿。根因是两处拷贝遗漏：

1. `store.go` 的 `stCopySnapshot` 只深拷贝了 `Turns/Inflight/Pending/Inbox`，`Messages/Tasks/Asks` 仍是浅拷贝
   （`Messages` 内含 `ToolCalls[].Arguments` / `Mentions` / `Request.Tools` 等引用字段）。于是 `SaveSnapshot` 的入参
   与 Store、以及 `LoadChat` 返回的快照与 Store 共享底层数组。
2. `chat.go` 的 `cloneSnapshot` 同样只做切片浅拷贝（`Messages`、`Inbox`、`Tasks`），且 `cloneTurn` 未拷贝
   `Actor.Tools` 的切片；`Chat.Snapshot()` 因此可被调用方修改内部快照。

最小修复：`stCopySnapshot` 对 `Messages` 逐条 `stCopyMessage`，并复制 `Tasks/Asks` 切片；`cloneSnapshot` 对
`Messages`/`Inbox` 逐条深拷贝、复制 `Tasks`，`cloneTurn` 用 `stCopyActor` 拷贝 Actor。未改动任何状态语义或既有断言。

## P3（事件层优化）

| ID | 行为 | 旧证据 | 新证据 | 状态 |
|---|---|---|---|---|
| P3-G6 | 订阅者隔离 + `event_lagged`：慢消费者不再被关闭，溢出时丢弃事件并合成一条标记，订阅保持可用；publish/deliver 恒不阻塞；lagged 不写 Store/ring、不新分配 Seq | 无（旧 emitter 无 per-subscriber lag 语义；§5.7“慢消费者只丢 delta，并补 `event_lagged{seq}`”、§7 G6/G11） | `TestEventHubSlowSubscriberGetsLagged`、`TestEventHubLaggedThenRecovers`、`TestEventHubLaggedCoalesced`、`TestEventHubPublishNeverBlocksOnSlowSubscriber`、`TestEventHubSubscribeFromAfterLagged`、`TestEventHubSlowSubscriberDoesNotBlockPublisher`（旧用例断言改为新语义） | 已覆盖 |
| P3-G16 | Archive/Delete admission seam：单一 `idleForLifecycle` 判定覆盖 turn / 悬空工具 / task / ask / inbox（discarded、consumed 不阻塞）；非 idle 一律 `CodeBusy` 且不自动 stop；idle 归档 `chat_archived`、删除 `chat_deleted`；归档后变更类命令在 loop 入口 gate 成 `CodeArchived`；Delete 显式上报 discarded inbox（`reason=chat_deleted`）并清 timer / 命令日志 / 停 loop | §5.6 idle 定义、§6.5.3“archive 是 admission seam：先问 owner”“归档后 pre-step 被 gate 成 blocked”、§7 G16 | `TestArchiveRejectsBusyStates`、`TestArchiveAllowsDiscardedInbox`、`TestArchiveThenSendRejected`、`TestArchiveIdempotent`、`TestDeleteRejectsBusy`、`TestDeleteIdleReportsDiscardedAndStops`、`TestDeleteArchivedAllowed`；`TestArchiveAndDeleteLifecycle` 保持绿 | 已覆盖 |
| P3-G4 | Stop 三态 + 安全点：`graceful` 在 Step 终态或最后一个非 settled 工具 settle 的安全点停，无安全点则退化为自然结束后停；`immediate` 按 CancelMode 分别 direct-settle(cancelled) / cancel-ctx / wait-natural；`after_turn` 只置 `stopAfter`；轮终态用 `stopReason`（stop_graceful / stop_immediate）而非写死常量；Stop 幂等；停止后立即 Snapshot 可见 restored/settled 状态且 revision 单调 | §5.11.3“Stop 与插话不同”、§7 G4、§12“StopImmediate 按 CancelMode 得到 cancelled / 等待自然结束” | `TestStopImmediateCooperativeWaitingSettlesCancelled`、`TestStopImmediateAbortDoesNotSettle`、`TestStopImmediateNoneWaitsNaturalEnd`、`TestStopGracefulAtStepBoundary`、`TestStopGracefulNoBoundaryFallsBackToAfterTurn`、`TestStopAfterTurnCompletesNaturally`、`TestStopIdempotent`；`TestStopImmediateInterruptsTurn`、`TestStopGracefulKeepsQueuedForLater` 保持绿 | 已覆盖 |
| P3-G19 | 显式状态变更事件 + Retry 生命周期：`state_changed{scope,id,from,to,reason,attempt}` 覆盖 chat/turn/step/tool/task/ask/member；只在真实合法转移后发一次，重复同状态 update 不重复；`TurnUpdate.Retry` 驱动 scheduled→TurnRetrying / running / succeeded（step 进展）/ exhausted（轮 error/interrupted）并保留 Retry 状态在 `TurnState.Retry`（单一状态源） | §5.11.3“每次转移发 state_changed”“Retry 是一等状态”、§7 G19 | `TestStateChangedEveryObject`、`TestRetryLifecycleScheduledSucceeded`、`TestRetryExhaustedOnTurnError`、`TestLLMRetryEmitsRetryState`；`TestLLMRetryEmitsStepRetrying` 保持绿 | 已覆盖 |
| P3-G14 | request envelope：`TurnState.Request` 在开轮时冻结 provider/model/agent/role/effort/tools、MessageCount 与上下文 sha256；随快照持久化（旧快照 → nil，不改 schema 版本）；resume/fork 复制；`Chat.RequestEnvelope(turnID)` 只读查询 | §7 G14/B14“每个 attempt 记录完整请求头，供重放/fork 纯函数重建” | `TestRequestEnvelopeFrozenAndPersisted`、`TestRequestEnvelopeHashStable` | 已覆盖 |
| P3-G7 | 工具策略只收窄 + 执行面 `tool_call_denied`：`ToolCallState.Name` 附着工具名；`ToolOutcome=denied`；Pinned/Retry/Target 的 `ToolSelector` 一律 `intersectTools`（want 空 = 继承、allow 交集、deny 并集、deny 优先、空交集用 deny 表达全禁）；adapter 按本轮 `Actor.Tools` 过滤 Catalog，并在 `Dispatch` 入口拒绝不允许的调用（不调 inner、返回稳定错误回执、settled/denied）；Chat 发 `tool_call_denied`（payload=ToolCallState）而非 `tool_call_ended`，并带 `state_changed{scope:tool,to:settled,reason:tool_denied}` | §5.10 工具策略“只收窄 / 拒绝发 tool_call_denied”、§11 不变量 4“权限只收窄”、§7 G7 | `TestIntersectToolsOnlyNarrows`、`TestMergeActorToolsNarrows`、`TestToolDeniedEvent`（core）；`TestCatalogFilteredByPolicy`、`TestToolDispatchDenied`、`TestToolPolicyDenyWins`、`TestPinnedCannotExpand`（adapter）；既有 adapter/parity/conformance 全绿 | 已覆盖 |
| P3-G8 | 工具批次有界并发 + 按 call 顺序合并：`RuntimeConfig.ToolConcurrency`（0/1 = 串行，默认行为逐字节不变；>1 = 最多 N 个**同步** Dispatch 并发）；主 goroutine 顺序执行 BeforeTool 并生成 plan（`ActionDrop` / `Tools==nil` 合成结果按序收集），`tool_dispatch` 事件先按序记录再并发派发；并发后按 i 顺序回填（错误回执 / Pending 串行 await / 同步结果），deliverToolResult（含 AfterTool）与落库顺序 = call 顺序；Pending 不参与并发等待、无 Inbox 仍走旧挂起返回；首错只影响该调用错误回执、不取消在飞同步调用；并发上限 `sem`（n<=0 视为 1） | §5.10“同一 Step 的多个工具：有界并发 + 首错仲裁 + 按 call id 顺序合并为一个批次回执”、§6.2(7)“同一 step 工具并行、按顺序合并”、§7 G8 | `TestToolBatchSerialDefault`、`TestToolBatchConcurrent`、`TestToolBatchBoundedConcurrency`、`TestToolBatchConcurrentPendingSerial`、`TestToolBatchConcurrentErrorIsolated`、`TestToolBatchConcurrentNoDispatch`；既有 pending/insert/lifecycle/engine_concurrency 全绿 | 已覆盖 |
| P3-G5 | 审批 fail-closed（G5 审批部分）：`Config.Approval` + `Config.RequireApproval(tool)`；`toolInvoker.Dispatch` 顺序 `policy.Check` → 审批 gate → `normalizeTaskCall` → `inner.Dispatch`；需要审批时 `Approval==nil` → `approval_unavailable`，`ApprovalFunc` 返回 error → `approval_error`（不上抛引擎），只有 `allowed-once` 放行，`deny`/空值/未知值 → `approval_denied`；拒绝不调 inner、发 `settled/denied(reason)` + 稳定错误回执，Chat 发 `tool_call_denied`；policy deny 优先于审批，`RequireApproval` 未命中不调用审批；allow-once 只对本次调用生效 | §5.10 工具策略、§6.5.4「审批 fail-closed：只有 `allowed-once` 允许；policy 只有 `ask / never`」、§7 G5 | `TestApprovalNilFailsClosed`、`TestApprovalDeny`、`TestApprovalAllowOnce`、`TestApprovalErrorDenies`、`TestApprovalOnlyWhenRequired`、`TestApprovalAfterPolicyDeny`、`TestApprovalDeniedEventAndUpdate`（adapter） | 已覆盖 |
| P3-G18 | 成员增删 / 模式转换语义闭环：`ParticipantState` 记录 `JoinedMessage` / `Transcript` / `TranscriptSummary` / `Reassign`；开轮按发言成员视角切片上下文（full / from_now / summary，单聊仍全量），`TurnState.Request.MessageCount/ContextHash` 随切片冻结；移除时按 `ReassignPolicy`（transfer 默认 / detach / cancel）处理名下未完成任务，成员全部离开一律 cancel；移除当前发言者在工具/步骤安全点停轮（`stopReason=member_removed`），不立即 settle 在飞工具、不提前取消 ctx；`ParticipantPatch` 可改 transcript/summary（下一轮生效）；`Snapshot.Targets` 与成员同序持久化，resume/fork 恢复 @mention 与 LLM/Thinking/Tools 路由（旧快照从 Members 重建最小 Target 降级） | §5.9“按 TranscriptPolicy 交接 / 在飞工作按 ReassignPolicy 处理 / 成员操作原子生效”、§7 G18 | `TestTranscriptFromNowFiltersHistory`、`TestTranscriptFullKeepsHistory`、`TestTranscriptSummaryUsesSummaryAndPostJoin`、`TestTranscriptSummaryEmptyUsesPlaceholder`、`TestTranscriptPolicyPersistsAcrossResume`、`TestReassignPolicyDetach`、`TestReassignPolicyCancel`、`TestReassignPolicyRemoveOverride`、`TestRemoveActiveSpeakerStopsAtSafePoint`、`TestMemberUpdateTranscriptPatch`；`TestTaskReassignedOnMemberRemoval`（transfer 默认）、`TestTaskCancelledWhenLastMemberRemoved` 保持绿；`TestResumeRestoresTargetsAndMention`、`TestResumeLegacySnapshotRebuildsTargetsFromMembers`、`TestForkCopiesTargets`（快照 targets 恢复） | 已覆盖 |
| P3-G24 | 流式增量瞬态通道：`Chat.SubscribeDeltas(buffer)` + `TurnRequest.OnDelta(MessageDelta)`；delta **不占 Event.Seq、不写 Store、不进快照**，权威文本仍以轮末 assistant Message 为准；每 Chat 一个 deltaHub 非阻塞扇出，满缓冲丢最旧并在下一帧携带累计 `Dropped`；Close/Chat 收口关闭通道；internal/run 的 `StepRequest.OnDelta(StepDelta)` 由 runner 补 TurnID/Step 后转发 | §5.7“慢消费者只丢 delta”、§12“流式链路不写库”；P3.2 前置（避免逐 token bbolt 写） | `TestDeltaStreamFillsIDsAndSkipsStore`、`TestDeltaSlowSubscriberDropsWithoutBlocking`、`TestDeltaSubscriptionCloseAndChatShutdown`、`TestInternalRunnerForwardsDeltas` | 已覆盖 |
| P3-G25 | 宿主嵌入 + 截断终态：`ChatOptions.History` 注入既有上下文（只写消息、不开轮、不发 `message_committed`、随快照持久化、参与后续每轮上下文；Resume 以 Store 快照为准）；`TurnResult.Incomplete` 让 `finish=length` 且无续写额度收口为 `TurnIncomplete`（`turn_completed{status:incomplete}`）而非 `TurnError`，partial assistant 保留 | §5.9 上下文来源、§5.11 `incomplete` 终态；P3.2 生产接入前置 | `TestChatHistorySeed`、`TestInternalRunnerIncompleteTurnStatus` | 已覆盖 |

### P3-G6 订阅者隔离 / lag（P3.7）

只改 agent 仓事件层（`agent/src/event.go`、`event_test.go`、`types.go` 的 `Lagged` 载荷 + `EventLagged` 常量）。

**语义**

- `EventType EventLagged = "event_lagged"`，payload `Lagged{Seq, Dropped}`：`Seq` 是触发标记（第一个被丢弃）事件的 Seq，
  也是消费者缺失起点；`Dropped` 是自上次成功入队正常事件以来的累计丢弃数。
- `Subscription.offer` 全路径非阻塞（不持 `hub.mu`、不递归 offer/deliver）：
  - 通道可写 → 正常入队，清除 lag 状态（`lagPending=false`、丢弃计数清零）。
  - 通道满 → **不关闭订阅**；丢弃当前事件并 `dropped++`。若当前无待确认标记，取走通道最旧事件腾槽位，
    再非阻塞写入 `Event{Type:EventLagged, ChatID, Seq:被丢弃事件 Seq, Time, Data:Lagged{} }`；容量 1 也能工作
    （取走唯一一条 → 放入标记）。
  - `lagPending` 标记在队期间继续丢弃只累加计数、不再插标记（一次溢出期最多一条，避免淹没消费者）；
    下一次正常事件成功入队后清 `lagPending`，之后新的溢出期再补标记。
  - 取/发遇消费者并发竞争失败 → 放弃本次标记，不阻塞、不关闭，下次溢出重试。
- 标记不新分配 Seq（复用被丢弃事件的 Seq），因此 `Event.Seq` 仍单调；lagged 路径不写 ring、不写 Store。
- `Subscription.Close` 清空丢弃计数；关闭后 offer 直接返回。
- 消费方收到 lagged 后用 `SubscribeFrom(lastSeen)` 或 `Snapshot()` 重建；ring 已淘汰的缺口只能靠 Snapshot 补。

**验收**

- 溢出 + 标记：buffer=2 时一条正常事件 + 一条 `event_lagged`（`Dropped>=1`、`Seq` 为缺口起点）；buffer=1 只留标记但订阅未关闭。
- 恢复：收到标记后逐条消费，后续事件按序到达且订阅可用。
- 合并：buffer=1/4 连发 20 条，标记数 ≤ 正常事件数+1，`Dropped` 汇总在合理范围。
- 不阻塞：慢订阅（buffer=1、永不消费）+ 1000 次 publish 在 1s 内完成。
- 重建：收到 lagged 后 `SubscribeFrom(lagged.Seq)`，ring 内回放无重复且 Seq 严格递增（gap 允许），并继续收实时事件。

回跑命令（2026-11-25，全绿）：

```text
cd agent/src && gofmt -w event.go event_test.go types.go && go vet ./... && go test -count=1 -race ./...
cd agent/src && go test -count=5 -race -run 'TestEventHubSlowSubscriberGetsLagged|TestEventHubLaggedThenRecovers|TestEventHubLaggedCoalesced|TestEventHubPublishNeverBlocksOnSlowSubscriber|TestEventHubSubscribeFromAfterLagged|TestEventHubSlowSubscriberDoesNotBlockPublisher' .
cd agent/chatadapter/src && go test -count=1 -race ./...
cd agent/parity/src && go test -count=1 -race ./...
```

### P3-G16 Archive/Delete admission seam（P3.10）

只改 agent 仓（`agent/src/chat.go`、`types.go`、`lifecycle_test.go`）。

**idle 判定（单一 helper，Archive/Delete 共用）**

`func (c *Chat) idleForLifecycle() (bool, string)` 按固定顺序返回第一个命中的在飞来源：

1. `c.active >= 0` → `"turn in flight"`（running / awaiting_* / retrying 等任意活跃轮）。
2. 任一 turn 的 `Inflight` 存在非 `settled` 调用 → `"tool in flight"`。这条覆盖 `active` 被异常清空后的悬空调用
   （例如 runner 已返回但未 settle 的 waiting 工具）。
3. 任一 task `TaskPending || TaskRunning` → `"task in flight"`（含 turn 已收口但任务投影仍在跑的悬空任务）。
4. 任一 ask `AskPending` → `"ask pending"`。
5. 任一 inbox `InboxQueued/InboxBlocked/InboxClaimed/InboxInserted` → `"inbox pending"`；`InboxDiscarded` / `InboxConsumed`
   是终态，**不阻塞**（修掉旧实现 `len(c.inbox) > 0` 的过严判断）。

`taskTimers` / `askTimers` 里残留的终态项不算 busy；Archive/Delete 会显式清掉（`stopAllTaskPolls` / `stopAllAskTimers`）。

**Archive**

- 非 idle → `reject(CodeBusy, reason)`，**不自动 stop**（先问 owner，owner 忙就拒绝）。
- idle → `status=ChatArchived`，清残留 task/ask timer，accept，emit `chat_archived`，publish snapshot。
- 已 `ChatArchived` 时重复 Archive → 幂等 accept，不重复事件/快照。
- 归档后的 gate：新增 `CodeArchived = "chat_archived"`。`changeCommand` 覆盖 Send / Stop / Retry / ResumeTurn /
  Inbox* / ToolDetach·ToolCancel / TaskCancel / AskOpen·Answer·Cancel / Member* / ArtifactPut / SubmitToolResult
  （内部 turn_done/turn_update/task_poll/task_poll_done 与 ask_timeout 无 Receipt，不 gate）。
  loop 入口统一 `reject(CodeArchived)`；lifecycle Archive（幂等）/ Delete 由 `archivedAllowedCommand` 放行。
- `enqueue` 在写命令日志前判断归档：变更命令**不落 durable 命令日志**（避免无谓 splice 行），但仍以 accepted
  入 mailbox，由 loop 异步 `command_rejected{code:chat_archived}` 收口（与 busy 拒绝的 Receipt 语义一致）。
  查询类（InboxList / AskList / Snapshot）不经过 loop，不受影响。

**Delete**

- 非 idle → `reject(CodeBusy)`；不关闭 loop（可继续观察/重试）。
- idle（包括已 archived）→ 先对每个 `InboxDiscarded` 项 emit `inbox_changed{item,status:discarded,reason:"chat_deleted"}`，
  再 `status=ChatDeleted`、accept、emit `chat_deleted`、publish snapshot；随后停全部 task/ask timer、`clearCommandLog`、
  `closedFlag=true`、`stopLoop`。
- 已 `ChatDeleted` 时（正常路径不可达，loop 已停）幂等 accept 并 `stopLoop`。
- 删除后 `Send`/`enqueue` 在 `closedFlag` 或快照 `ChatDeleted` 上直接返回 `CodeDeleted`（accepted=false），**不写命令日志**；
  durable mailbox 在 `start`/重放阶段也会先命中该 gate。

**测试**

- `TestArchiveRejectsBusyStates`：表驱动 active turn / 悬空 tool / running task / pending ask / queued inbox，
  每个用例 Archive 的 Receipt 仍 accepted（mailbox 准入），随后异步 `command_rejected` 的 `CodeBusy` reason 精确匹配；
  归档不生效。
- `TestArchiveAllowsDiscardedInbox`：inbox 只有 discarded 项时 Archive 成功（旧 `len(inbox)>0` 会误拒）；
  discarded 项在归档后仍保留在快照。
- `TestArchiveThenSendRejected`：Archive 后 Send / InboxUpdate / AskOpen 均异步 `CodeArchived`，无新消息/turn/ask/inbox 项，
  且命令日志无归档后新增行。
- `TestArchiveIdempotent`：重复 Archive 只有 1 个 `chat_archived`，两次命令都被 accept。
- `TestDeleteRejectsBusy`：active / task / ask / inbox 各一例，Delete 异步 `CodeBusy`，loop 仍存活。
- `TestDeleteIdleReportsDiscardedAndStops`：只含 discarded inbox 的 idle Chat（经 Store 快照 + Resume 装配；
  正常 discard 路径会把项从 `c.inbox` 移除，故需预置）→ Delete 成功，`inbox_changed(reason=chat_deleted)` 先于
  `chat_deleted`，命令日志清空、loop `Done` 关闭；随后 `Send` 返回 `CodeDeleted` 且不写命令日志。
- `TestDeleteArchivedAllowed`：Archive 后 Delete 成功。
- 旧 `TestArchiveAndDeleteLifecycle` 不变且保持绿（不依赖旧 inbox 过严断言）。

回跑命令（2026-11-25，全绿）：

```text
cd agent/src && gofmt -w chat.go types.go lifecycle_test.go && go vet ./... && go test -count=1 -race ./...
cd agent/src && go test -count=5 -race -run 'TestArchiveRejectsBusyStates|TestArchiveAllowsDiscardedInbox|TestArchiveThenSendRejected|TestArchiveIdempotent|TestDeleteRejectsBusy|TestDeleteIdleReportsDiscardedAndStops|TestDeleteArchivedAllowed' .
cd agent/chatadapter/src && go test -count=1 -race ./...
cd agent/parity/src && go test -count=1 -race ./...
```

### P3-G4 Stop 三态 + 安全点（P3.6）

只改 agent 仓（`agent/src/chat.go`、`stop_test.go`）。`Stop` 默认仍是 `StopGraceful`（公开 API 不变）。

**状态字段（只在 loop goroutine 读写）**

- `stopping`：本轮已被停止（终态按停止原因收口）。
- `stopGraceful`：已收到 `StopGraceful` 但还没遇到安全点；轮自然结束前一直 pending。
- `stopReason`：`stop_immediate` / `stop_graceful`，轮终态用它，不再写死 `"stop_immediate"`。
- `stopAfter`：`StopAfterTurn` / graceful 退化路径的“本轮结束后不自动起下一轮”。
- `atBoundary`：最近一次 runner 更新是否落在安全点的派生标记（不入快照）；每次 `startTurnBatch` /
  `handleTurnDone` 清空。

**三态分支**

| Mode | 行为 |
|---|---|
| `StopAfterTurn` | 只置 `stopAfter`；轮自然结束（complete / error），queued 保留，不起下一轮。 |
| `StopGraceful` | `stopGraceful=true`。若当前 `atBoundary` 为真 → 立即 `beginGracefulStop`；否则等后续更新到达安全点。轮自然结束前始终未到安全点 → 退化为 after-turn：自然终态、queued 保留。 |
| `StopImmediate` | `beginImmediateStop`：按每个在飞工具的 `CancelMode` 处理（见下），`stopping=true`、`stopReason=stop_immediate`。 |

**安全点（`trackBoundary` / `maybeStopAtSafePoint`）**

- `TurnUpdateStep` 进入 `complete / failed / cancelled` 且 `!hasBlockingInflight` → 安全点；
  步骤 `running / streaming / tool_batch / retrying` → 非安全点。
- `TurnUpdateTool` 的 `Phase==settled` 且 `!hasBlockingInflight`（`detached`/`settled` 不算阻塞）→ 安全点；
  其余工具更新 → 非安全点。task / ask / inbox 更新不构成安全点。
- 到达安全点时 `beginGracefulStop`：清 `stopGraceful`、置 `stopping`、`stopReason=stop_graceful`、
  投 `TurnInputStop{reason}`（best-effort，不阻塞）、取消 turn ctx、publish snapshot。
- 自然收口优先：graceful 停在本轮边界时 runner 可能恰好返回 nil（例如最后一个工具 settle 后立即
  结束），此时轮终态保持 `complete`，不伪造 `interrupted`；只有 runner 因 ctx 取消/错误返回时才
  收口为 `interrupted{reason:stop_graceful}`。

**StopImmediate 的 CancelMode 矩阵**

- `waiting + cooperative`：直接 `Transition(ToolSettled, ToolCancelled, "stop_immediate")`，发
  `tool_call_ended`，`RefreshInterruptibility`，**不等待 runner**。
- `abort`：不直接 settle；由 turn ctx 取消交给 runner/工具中止。
- `none`：不直接 settle、**不取消 ctx**（只能等自然结束）；工具状态完全由 runner 的 settled 决定。
- 只要存在任何未收口（非 settled/detached）的 `none` 工具，本轮不调用 `activeCancel`，只投 Stop 输入并
  标记 `stopping`；工具/轮自然结束后按 `interrupted` 收口。其余情况（无 none 阻塞，含 abort-only 与
  cooperative 已 settle）调用 `activeCancel`，停止 LLM 继续生成。

**幂等与快照**

- `active<0`：`accept` 后 no-op。
- `stopping` 已置位：重复 Stop 只 `accept` + publish，不重复 settle / 不重复 `tool_call_ended`。
- Stop 处理完立即 `publishSnapshot`：cooperative 已 `settled/cancelled`、abort/running 保持原状态、
  Turn 仍 active（或已 interrupted）；`revision` 只随事件单调递增。
- `handleToolCancel` 语义与 immediate 的 cooperative 分支一致（settled/cancelled），但保留自己的
  reject 路径（`CancelNoneMode` → `CodeToolNotInterruptible`），不复用 Stop 的静默分支。

**测试**

- `TestStopImmediateCooperativeWaitingSettlesCancelled`：waiting+cooperative 被直接 settle，事件
  `tool_call_ended` 恰一条，Snapshot revision 不倒退。
- `TestStopImmediateAbortDoesNotSettle`：abort 只取消 ctx，runner 未 settle 时 Inflight 仍 `waiting`，
  轮 `interrupted`。
- `TestStopImmediateNoneWaitsNaturalEnd`：none 不被 Stop 强杀；Stop 输入到达 runner、轮短暂仍 active，
  外部释放后自然 settle(done)，轮 `interrupted`（工具状态未被伪造）。
- `TestStopGracefulAtStepBoundary`：StepComplete 安全点立即停，`interrupted{stop_graceful}`，queued 保留。
- `TestStopGracefulNoBoundaryFallsBackToAfterTurn`：`sideEffectRunner`（运行时无安全点）自然结束为
  `complete`，queued 保留（旧 `TestStopGracefulKeepsQueuedForLater` 语义不回归）。
- `TestStopAfterTurnCompletesNaturally`：本轮 `complete`，queued 保留且不自动起下一轮。
- `TestStopIdempotent`：连续两次 StopImmediate 只有 1 条 `tool_call_ended` / `turn_interrupted`。

回跑命令（2026-11-25，全绿）：

```text
cd agent/src && gofmt -w chat.go stop_test.go && go vet ./... && go test -count=1 -race ./...
cd agent/src && go test -count=5 -race -run 'TestStopImmediateCooperativeWaitingSettlesCancelled|TestStopImmediateAbortDoesNotSettle|TestStopImmediateNoneWaitsNaturalEnd|TestStopGracefulAtStepBoundary|TestStopGracefulNoBoundaryFallsBackToAfterTurn|TestStopAfterTurnCompletesNaturally|TestStopIdempotent' .
cd agent/chatadapter/src && go test -count=1 -race ./...
cd agent/parity/src && go test -count=1 -race ./...
```

### P3-G18 成员增删 / 模式转换语义闭环（P3.8）

只改 agent 仓（`agent/src/types.go`、`chat.go`、新 `handoff_test.go`）；不改 chatadapter /
parity / 主仓，不自造 LLM 摘要（summary 由宿主通过 `WithTranscriptSummary` 提供）。

**数据模型**

- `ParticipantState` 新增 `JoinedMessage`（加入时 `len(messages)`）、`Transcript`、`TranscriptSummary`、
  `Reassign`（加入时记录，移除时按被移除成员的策略执行；空 = transfer）。旧快照缺这些字段 → 零值 =
  full / transfer，不改 snapshot schema 版本；resume/fork 随成员切片复制。
- `memberOptions` 新增 `Summary` / `Reassign`；`WithTranscriptSummary(text)`、`WithReassignPolicy(p)`。
- `ReassignPolicy`：`transfer`（默认）/ `detach` / `cancel`。
- `ParticipantPatch` 新增 `Transcript` / `TranscriptSummary`（update 允许改，下一次开轮生效；
  本轮 `TurnState.Request` 已冻结，不回溯）。

**Resume / Fork 的 targets 恢复（缺陷修复）**

P3.8 回归暴露：`Chat.targets`（`Target` 列表：Agent/Role/LLM/Thinking/Tools）只存在内存与
`Agent.meta.targets` 里，没进快照 → Resume/Fork 后 `targets` 为空，群聊 `@mention` 与
LLM/Thinking/Tools 路由全部丢失（`resolveActor` 回落 `members[0]` 与进程默认 Actor）。

- `Snapshot` 新增 `Targets []Target`（`json:"targets,omitempty"`），与 `Chat.Members` 同序；
  `Target` 全部字段可 JSON 序列化（默认字段名，无 tag），外部磁盘 Store 可无损往返。
  schema 版本不变（旧快照缺字段 = nil）。
- `buildSnapshot` 写 `stCopyTargets(c.targets)`（`ToolSelector.Allow/Deny` 深拷贝），
  因此每次 emit 落库的快照都带完整 targets；`cloneSnapshot` / `stCopySnapshot` 同样深拷贝
  `Targets`（`Snapshot()` 副本与 Store 记录均不共享切片）。
- `restoreTargets(s)`（`restore` 与 `restoreFromSnapshot` 共用）按成员数对齐：
  - `len(Targets) == len(Members) && > 0` → 直接深拷贝（完整配置）；
  - 长度不一致 → 保留前 `min(len(Targets), len(Members))` 项，剩余成员补最小
    `Target{Agent, Role}`，多余 targets 丢弃（成员数优先，索引始终对齐 `c.members`）；
  - 旧快照无 `Targets` → 从 `Members` 重建最小 `Target{Agent, Role}`（**降级但可用**：
    能正确路由成员与 agent/role；LLM/Thinking/Tools 细化配置在旧快照里本不存在）。
    `Target.Agent` 缺失时用成员的 Agent 兜底。
  - resume 后第一次 `buildSnapshot`（`chat_restored` 落库）即把重建结果写回完整 targets，
    后续 resume/fork 不再降级。
- 快照是唯一权威来源：`Agent.ResumeChat`/`ForkChat` 仍会把 `chatMeta.targets` 传给
  `newChat`（保证构造期成员数），但 `restore`/`restoreFromSnapshot` 随后用快照覆盖，
  **不以 meta 覆盖快照**（meta 只反映 CreateChat 初值，运行期 Add/UpdateParticipant 不回写）。

**上下文切片（`contextForParticipant`，开轮时调用一次）**

| 条件 | 送给 Runner 的 `TurnRequest.Messages` |
|---|---|
| 发言者为空 / 单聊（`Mode != group`）/ 找不到成员 | 全量历史（旧单聊行为不变） |
| `TranscriptFull` 或零值 | 全量历史 |
| `TranscriptFromNow` | `messages[clamp(JoinedMessage):]`（含加入后追加的系统通知） |
| `TranscriptSummary` | 一条 `RoleSystem "历史摘要："+TranscriptSummary`（空则 `历史摘要：（无）`）+ 从 `JoinedMessage` 起的新消息；加入前完整历史不再发送 |

- 返回值永远是副本，不修改 `c.messages`；`JoinedMessage` 统一 clamp 到 `[0, len(messages)]`
  （fork 截断到更早历史时仍安全）。
- `RequestEnvelope.MessageCount/ContextHash` 按同一份切片冻结；`appendSystemMessage` 仍只是展示板
  通知（加入通知本身不再充当上下文交接）。

**ReassignPolicy（`reassignTasks(removedID, policy)`）**

| 策略 | 仍有成员 | 无成员（全部离开） |
|---|---|---|
| `transfer`（默认/未知） | 转给 `members[0]`，发 `task_reassigned{task_id,from,to}` + `task_updated` | `cancelled{error=member_removed}` + `state_changed` + `task_updated` |
| `detach` | `detached`，`Error=""`，保留 `CallID/TurnID`，只发 `state_changed` + `task_updated`（不发 `task_reassigned`） | 同左：一律 `cancelled{member_removed}` |
| `cancel` | `cancelled{error=member_removed}` + `state_changed` + `task_updated` | 同左 |

- 只处理 `pending/running`；终态任务不动。
- `RemoveParticipant(id, opts...)` 的 `WithReassignPolicy` 覆盖该次移除策略（优先于成员记录的 `Reassign`）。

**移除当前发言者 → 安全点停轮**

- `handleMember remove` 检测 `turns[active].Participant == removed.ID`（且未 stopping、未终态）：
  置 `stopGraceful=true`、`stopReason="member_removed"`；若当前 `atBoundary` 立即 `beginGracefulStop`，
  否则等下一次安全点 update 由 `maybeStopAtSafePoint` 收口。不立即 settle 在飞工具、不提前取消 ctx
  （取消只发生在安全点），也不发用户 Stop 的 Receipt。
- `beginGracefulStop` 不再无条件覆盖 `stopReason`：预置的 `member_removed` 保留；`handleTurnDone` 在
  `stopping` 时用它作为终态原因（`turn_interrupted{reason=member_removed}`），runner 的 `ctx canceled`
  不覆盖稳定原因码；若 runner 在停止前已回 nil，则保持 `complete`。
- 移除其他成员只做 presence/task 处理（既有）。事件顺序保持
  `participant_removed → 系统消息 → task_updated/task_reassigned → mode_changed`，安全点收口后异步产生
  `turn_interrupted`；移除后 `setMemberStatus` 不复活已删除成员；queued inbox 保留，剩余成员可继续。

**测试**

- `TestTranscriptFromNowFiltersHistory` / `TestTranscriptFullKeepsHistory`：同一条单聊历史下加人，
  分别断言不含 / 含加入前 user+assistant；`MessageCount` 与切片长度一致。
- `TestTranscriptSummaryUsesSummaryAndPostJoin` / `TestTranscriptSummaryEmptyUsesPlaceholder`：
  首条 system 为 `历史摘要：要点`（空摘要用 `（无）`），且不含加入前正文。
- `TestTranscriptPolicyPersistsAcrossResume`：FromNow + `JoinedMessage=2` 写入 MemoryStore，Resume 后
  下一轮（@mention 定位成员，targets 已随快照恢复）仍从加入点起。
- `TestResumeRestoresTargetsAndMention`：2 个 Target（p2 带 Role/LLM/Thinking/Tools allow+deny）
  CreateChat → 一轮 → Shutdown → 同 Store Resume；断言快照 `Targets` 与创建时一致且 JSON 往返、
  `@reviewer` 命中 `Turn.Participant=p2`、`Turn.Actor`/`TurnRequest.Actor` 的 Agent/Role/LLM/
  Thinking/Tools 与 target 一致、`RequestEnvelope.Tools=["search"]`（target allow 生效）。
- `TestResumeLegacySnapshotRebuildsTargetsFromMembers`：手工构造无 `Targets` 的快照（两个 Members），
  Resume 后 `targets` 长度=2、Agent/Role 与成员对应，无 mention 发送不 panic 且由 p1 开轮
  （round_robin + 重建的 agent/role），Store 中落地的快照已写回完整 `Targets`。
- `TestForkCopiesTargets`：源 Chat 创建后 `AddParticipant`（`meta.targets` 仍是初值），Fork 的
  `targets` 与源快照一致（含运行期新增的 LLM/Thinking/Tools）；`Snapshot()` 副本改 Tools 不回渗；
  fork 移除 p2 后源 targets/members 不变。
- `TestReassignPolicyDetach` / `TestReassignPolicyCancel` / `TestReassignPolicyRemoveOverride`：
  `detached` 无 error、保留 call/turn、无 `task_reassigned`；`cancelled{member_removed}`；remove opts
  覆盖加入时策略。transfer 默认由既有 `TestTaskReassignedOnMemberRemoval` 覆盖。
- `TestRemoveActiveSpeakerStopsAtSafePoint`：p1 发言中（StepRunning）移除 p1 → 安全点（StepComplete）
  前轮仍 active；到达后 `interrupted{member_removed}`，p1 消失、p2 仍 active、queued 保留；随后
  Send 由 p2 继续并消费保留队列。
- `TestMemberUpdateTranscriptPatch`：patch 为 summary 后下一轮上下文首条即摘要。

回跑命令（2026-11-25，全绿）：

```text
cd agent/src && gofmt -w chat.go types.go store.go handoff_test.go resume_test.go && go vet ./... && go test -count=1 -race ./...
cd agent/src && go test -count=5 -race -run 'TestTranscript|TestReassignPolicy|TestRemoveActiveSpeaker|TestMemberUpdateTranscriptPatch' .
cd agent/src && go test -count=5 -race -run 'TestResumeRestoresTargetsAndMention|TestResumeLegacySnapshotRebuildsTargetsFromMembers|TestForkCopiesTargets' .
cd agent/chatadapter/src && go test -count=1 -race ./...
cd agent/parity/src && go test -count=1 -race ./...
```

### P3-G19 显式状态变更事件 + Retry 生命周期（P3.9）

只改 agent 仓（`agent/src/types.go`、`chat.go`、`store.go` 的深拷贝、新测试）与
`agent/chatadapter/src/events.go` + `events_test.go`；不改主仓、不改 chat 引擎语义。

**state_changed 全覆盖（单一出口 `(*Chat).emitState`）**

载荷固定为 `StateChanged{Scope, ID, From, To, Reason, Attempt}`；`emitState` 在
`From == To` 时直接返回，因此**同一状态重复上报不会产生第二个事件**。调用方一律在
状态成功转移之后、用转移前的值作为 `From` 调用；非法转移不写状态也不发事件。

| Scope | 转移点 | Reason |
|---|---|---|
| `chat` | idle/empty→busy（开轮）、busy→idle（轮结束）、→archived、→deleted、→empty（最后成员移除） | turn_start / turn_done / archive / delete / last_member_removed |
| `turn` | pending→running（开轮）、→awaiting_tool/task/user/continue、→retrying、→complete/incomplete/error/interrupted/superseded（`transitionTurn` 统一出口） | send / task_wait / ask / runner_update / stop_* |
| `step` | 每次 `TurnUpdateStep` 的 Status 变化（新 step 视为从 pending 起步；只发合法边） | runner_update |
| `tool` | `TurnUpdateTool` 的 Phase 变化、detach、cancel、StopImmediate 的 cooperative settle、task poll/取消的 settle | runner_update / detach / cancel / stop_immediate / task_* |
| `task` | pending/running→done/error/cancelled/detached（runner 上报、tool_result、poll、成员离开）；`task_reassigned` 仍单列（仅归属变化，不是状态转移） | runner_update / tool_result / task_poll / task_cancel / member_removed |
| `ask` | ""→pending（Open/Runner）、pending→answered/expired/cancelled（含超时自动答复与轮结束取消） | open / answer / timeout / cancel / turn_ended |
| `member` | active/busy/removed（`setMemberStatus` 与成员增删） | member_status / added / removed |

`chat` 的 busy→idle 事件先于 `chat_idle` 发送：保证 `chat_idle` 是 `Idle=true` 可见后的
最后一个事件（既有 e2e“终态 revision 一致”契约不回归）。resume 的 restore 不属于运行时
转移，不额外发 chat state_changed（既有 `chat_restored → turn_interrupted → 对账` 顺序不变）。

**Retry 状态机（权威状态仍是 `TurnState.Retry`）**

`TurnUpdate` 新增 `Retry *RetryState`；`handleTurnUpdate` 在分派 step/tool/task/ask 之前合并：

- `scheduled`：Turn 若可转移到 `TurnRetrying` 则转移；发 `retry_scheduled`（payload=RetryState）
  + `state_changed{scope:"retry",from:旧phase,to:"scheduled",attempt}`。
- `running` → `retry_started`；`exhausted` → `retry_exhausted`；`succeeded` → `retry_succeeded`
  （若 Turn 停在 retrying 则转回 running）。每个 phase 变化都伴随 retry scope 的 state_changed。
- 轮内后续 `StepRunning/StepStreaming/StepComplete` 且 phase 仍为 scheduled/running → 判定本次
  重试成功：phase=succeeded + `retry_succeeded` + Turn retrying→running。
- 轮进入 `error`/`interrupted` 且 phase 未 succeeded/exhausted → phase=exhausted +
  `retry_exhausted`（由 `transitionTurn` 统一收口）。
- 同一 phase 重复上报不重复发事件；适配层只映射 `scheduled`（`Max` 取 `RetryInfo.Count`，
  `NextAt=now+wait`，`LastError=ev.Text`），不猜测 exhausted/succeeded。

### P3-G14 request envelope（P3.9）

- `TurnState.Request *RequestEnvelope`：`turn_id/model/agent/role/effort/tools/message_count/
  context_hash/captured_at`。在 `startTurnBatch` 创建 turn 时冻结，之后不再变化。
- `Tools` = 本轮 Actor 的 `Tools.Allow` 排序；同时写入 `TurnRequest.Tools`。
- `ContextHash` = 对即将发送消息的规范化 JSON（只含 Role/Text/Name/ToolCalls{Name,Arguments}，
  剔除消息 ID/CreatedAt 与 tool call ID）做 sha256(hex)；同内容不同 ID/时间 → 同哈希，内容变化 → 哈希变化。
- 持久化：`TurnState` JSON 自动携带 `request`；旧快照无该字段 → nil；**不改 SnapshotSchemaVersion**。
  `cloneTurn` / `stCopyTurnState` 深拷贝 Request.Tools；resume 与 fork 原样复制。
- 只读查询：`(*Chat).RequestEnvelope(turnID) (RequestEnvelope, bool)`。

**测试**

- `TestStateChangedEveryObject`：脚本 runner 覆盖 chat/turn/step/tool/task/ask/member，断言每类
  scope 的 from→to 与实际转移一致；重复的 step/tool 终态不产生第二个 state_changed。
- `TestRetryLifecycleScheduledSucceeded`：事件顺序 `retry_scheduled → retry_succeeded`；Turn
  running→retrying→running→complete；`Retry.Phase=succeeded`，retry state_changed 的 attempt 正确。
- `TestRetryExhaustedOnTurnError`：scheduled 后轮 error → `retry_exhausted`、Turn=error、
  `Retry.Phase=exhausted`。
- `TestRequestEnvelopeFrozenAndPersisted`：字段/排序/MessageCount/hash 断言；继续对话不影响旧
  envelope；Shutdown→Resume 与 Fork 后仍在。
- `TestRequestEnvelopeHashStable`：ID/时间变化同哈希，内容变化哈希变化，tool call ID 不参与。
- `TestLLMRetryEmitsRetryState`（adapter）：`{Attempt:2,Count:3,WaitMilli:50}` → `Retry.Phase=scheduled`、
  `Attempt=2`、`Max=3`、`NextAt≈now+50ms`，且 StepRetrying 仍在。

回跑命令（2026-11-25，全绿）：

```text
cd agent/src && gofmt -w types.go chat.go store.go state_events_test.go envelope_test.go && go vet ./... && go test -count=1 -race ./...
cd agent/src && go test -count=5 -race -run 'TestStateChangedEveryObject|TestRetryLifecycleScheduledSucceeded|TestRetryExhaustedOnTurnError|TestRequestEnvelopeFrozenAndPersisted|TestRequestEnvelopeHashStable' .
cd agent/chatadapter/src && gofmt -w events.go events_test.go && go vet ./... && go test -count=1 -race ./...
cd agent/chatadapter/src && go test -count=5 -race -run 'TestLLMRetryEmitsRetryState|TestLLMRetryEmitsStepRetrying' .
cd agent/parity/src && go test -count=1 -race ./...
```

**parity 影响**：parity 只差分 Messages/Turn 终态，不看事件流；新增的 `state_changed` 属于
事件层差异（白名单），不改旧 `chat.Engine` 行为。adapter 的 `TestAdapterConformanceTwentySequentialTurns`
依赖“`chat_idle` 为终态最后一个事件”，已通过 chat busy→idle 事件先于 `chat_idle` 发送满足。

### P3-G7 工具策略收窄 + tool_call_denied（P3.4）

只改 agent 仓核心（`agent/src/types.go|state.go|chat.go` + 测试）与 `agent/chatadapter/src/adapter.go`
+ 测试；不改主仓与 chat 引擎语义。审批（RequireApproval）属 P3.3，本次不做。

**收窄规则（`intersectTools`）**

- want 的 `Allow`/`Deny` 都为空 → 继承 base（**空 selector 不是“全量覆盖”**）。
- Allow：base.Allow 空 = 全量 → 取 want.Allow；否则 `want.Allow ∩ base.Allow`；want 只给 Deny 时继承 base.Allow。
- Deny：`base.Deny ∪ want.Deny`（deny 优先：即使出现在 allow 中也一票否决）。
- 交集为空：空 Allow 会被解释为全量而扩权。实现保留 base.Allow（维持允许边界）并把 base.Allow
  并入 Deny，用 deny 优先表达“范围内全禁”；base.Allow 为空（全量）时交集不可能为空。
- `resolveActor` 的 Target 工具与 `mergeActor` 的覆盖项都走 `intersectTools`（旧代码直接替换，可扩权）。

**状态/事件（core）**

- `ToolOutcome` 新增 `denied`，进入 `stateToolOutcomeValid`；`ToolPending → settled(denied)` 合法
  （Dispatch 入口即拒绝，工具实现从未运行）。
- `ToolCallState.Name`（`json:"name,omitempty"`，旧快照为空）：后续阶段 update 未带 Name 时保留已知值。
- denied 落终态时：发 `tool_call_denied`（payload=ToolCallState），**不发** `tool_call_ended`；
  `state_changed{scope:"tool",to:"settled",reason:"tool_denied"}`（reason 不依赖 runner 填写）。
  重复终态 update 不重复发 denied。

**执行面（adapter）**

- `toolPolicy{Allow,Deny}` 从 `req.Actor.Tools` 构造；`Check` 先查 deny，再按 allow（空 = 全量）。
- `filteredCatalog` 只包装本轮 deps：`Servers` 原样转发；`Tools` 去除 deny 命中，allow 非空时只保留
  allow 命中；不修改共享 Catalog（并发轮次互不影响）。
- `toolInvoker.Dispatch` 入口先 `policy.Check(call.Name)`：不允许则不调用 inner，发
  `ToolCallState{Phase:settled, Outcome:denied, Reason:"tool_denied", CancelMode:none}`，返回
  `{"ok":false,"error":"tool_denied"}`（IsError），引擎据此继续下一步；Cancel/Detach 原样转发。
- 所有 toolInvoker 的 `emitTool` 路径补 `Name: call.Name`（waiting/settled/error/denied）。
- 空策略（Allow/Deny 都为空）不包装 Catalog，保持既有行为。

**测试**

- core `TestIntersectToolsOnlyNarrows`：表驱动覆盖继承 / allow 交集 / 空交集 / deny 优先 / deny 并集；
  用 `effectiveAllowed`（deny 优先 + 空 allow = 全量）断言实际可用集合。
- core `TestMergeActorToolsNarrows`：base allow [a] + over allow [a,b] 不含 b；空覆盖继承。
- core `TestToolDeniedEvent`：runner 先 dispatched(Name=secret) 再 settled/denied(无 Name)；断言
  `tool_call_denied` 一条、`tool_call_ended` 零条、state_changed(dispatched→settled, reason=tool_denied)、
  Turn.Inflight 保留 Name=secret/settled/denied。
- adapter `TestCatalogFilteredByPolicy`：目录 a/b/c + Allow[a,b]/Deny[b] → StepRequest.Tools=[a]，
  共享目录仍为 a/b/c。
- adapter `TestToolDispatchDenied`：LLM 请求 denied 工具；inner Dispatch=0；历史含错误回执；本轮
  继续到 final；update 含 settled/denied(Name=danger, Reason=tool_denied, CancelMode=none)。
- adapter `TestToolPolicyDenyWins`：deny 命中即使 allow 含也拒绝；allow 外拒绝；空策略全放行。
- adapter `TestPinnedCannotExpand`：Target allow[a] + Send WithTools allow[a,b] → Catalog 只暴露 a，
  request envelope 也只记录 a。

回跑命令（2026-11-25，全绿）：

```text
cd agent/src && gofmt -w types.go state.go chat.go toolpolicy_test.go && go vet ./... && go test -count=1 -race ./...
cd agent/src && go test -count=5 -race -run 'TestIntersectToolsOnlyNarrows|TestMergeActorToolsNarrows|TestToolDeniedEvent' .
cd agent/chatadapter/src && gofmt -w adapter.go toolpolicy_test.go && go vet ./... && go test -count=1 -race ./...
cd agent/chatadapter/src && go test -count=5 -race -run 'TestCatalogFilteredByPolicy|TestToolDispatchDenied|TestToolPolicyDenyWins|TestPinnedCannotExpand' .
cd agent/parity/src && go test -count=1 -race ./...
```

**parity 影响**：parity 新路径的 Actor 工具选择为空（allow 空 = 全量），adapter 不包装 Catalog，
`StepRequest.Tools` 与旧路径一致；`ToolCallState.Name` 只增加一个 omitempty JSON 字段，不影响
既有快照/事件断言。adapter 的全量 conformance/parity 用例保持绿。

### P3-G8 工具批次有界并发 + 按 call 顺序合并（P3.5）

只改 chat 引擎（`chat/src/engine.go` 的 `RuntimeConfig.ToolConcurrency` + `runToolBatchConcurrent`，
新增 `chat/src/tool_concurrency_test.go`）；不改 agent 仓与主仓源码。

**配置与默认行为**

- `RuntimeConfig.ToolConcurrency int`：`0` / `1` = 串行（默认零值 = 现有行为，原串行循环代码结构保持不变、
  逐字节一致）；`>1` = 同一 step 最多 N 个**同步** `Tools.Dispatch` 并发。
- `mergeDeps` 只在 per-turn 值 `<=0` 时继承 base（与其它 Config 字段同口径）；显式 `1` 可强制串行。
- 只有 `len(calls) > 1 && ToolConcurrency > 1` 才走并发批次；单调用 / 默认配置不进入新路径。

**并发路径（`runToolBatchConcurrent`）**

1. 主 goroutine 顺序执行 `BeforeTool`，生成每个调用的 plan（`i` = 原调用槽位）；
   `ActionDrop` / `Tools==nil` 的合成结果不需要 Dispatch，但仍按序收集；
   需要 Dispatch 的调用先**按序**记 `tool_dispatch` 事件日志（`rt.record` 非并发安全）。
2. 对需要 Dispatch 的调用用信号量（`sem := make(chan struct{}, n)`，`n<=0` 视为 1）+ `WaitGroup`
   并发执行；每个 goroutine 只写自己的 `outs[i]` 槽位，ctx 原样透传（取消时由 Dispatch 返回）。
   不 recover panic（与串行一致）。
3. `wg.Wait()` 后按 `i` 顺序走与原串行路径相同的分支：
   `derr != nil` → 该调用错误回执；`outcome.Pending && persist && canAwait` → `appendPendingPlaceholder`
   + `awaitPendingResult`（**串行**，一次一个，后发先至回执仍走 `heldResults`）；`outcome.Pending`
   无 Inbox → 旧挂起返回（终态 pending）；否则 `res = outcome.Result`；最后 `deliverToolResult`
   （含 `AfterTool`、落库、事件）——消息 / 记录顺序 = 模型给出的 call 顺序。
4. 首错仲裁：单个 Dispatch 返回错误只影响该调用自身错误回执，**不取消**其它已开始的同步调用
   （让在飞调用自然完成并按序回填）；与串行「每调用各自回执、继续下一个」一致，turn 继续到 final。
5. `AfterTool` 等生命周期回调只在主 goroutine 执行，不产生并发回调。

**测试（`chat/src/tool_concurrency_test.go`，fake Tools 记录 start/end/峰值，可设延迟/错误/Pending）**

- `TestToolBatchSerialDefault`：3 调用 + 默认 config(0) → 峰值 1、耗时 ≥ 2*delay（约 3*delay）、顺序正确。
- `TestToolBatchConcurrent`：3 调用 + 并发 3、每调用 60ms → 峰值 2..3、总耗时 < 2*delay；
  消息顺序仍 c1/c2/c3；BeforeTool/AfterTool 顺序 = before:c1..c3 / after:c1..c3（主 goroutine 按序）。
- `TestToolBatchBoundedConcurrency`：5 调用 + 并发 2 → 峰值恰为 2（且不超上限）。
- `TestToolBatchConcurrentPendingSerial`：2 调用，第二个 Pending → 并发派发后 c1 同步结果先回填，
  c2 按序占位 + await（Inbox 注入回执），不重复 Dispatch、占位就地回填，消息顺序 c1/c2。
- `TestToolBatchConcurrentErrorIsolated`：c2 派发 error，c1/c3 成功 → 各自回执正确、turn 继续 final。
- `TestToolBatchConcurrentNoDispatch`：ActionDrop / `Tools==nil` 的合成结果不派发但仍按 call 顺序
  收集（Drop 的调用 AfterTool 仍按序触发；无 invoker 全部合成 `[no tool invoker]`）。

回跑命令（2026-11-25，全绿）：

```text
cd chat/src && gofmt -w engine.go tool_concurrency_test.go && go vet ./... && go test -count=1 -race ./...
cd chat/src && go test -count=3 -race -run 'TestToolBatch' ./...
cd agent/src && go test -count=1 -race ./...
cd agent/chatadapter/src && go test -count=1 -race ./...
cd agent/parity/src && go test -count=1 -race ./...
```

**parity 影响**：`ToolConcurrency` 零值（parity / agent adapter / 生产未显式配置）→ 走原串行循环，
消息、事件日志、终态与 P3.4 完全一致；并发批次是纯 opt-in（>1），不进入 parity 默认路径。
事件日志在并发模式下先按序记完全部 `tool_dispatch` 再回填结果（工具仍是“各自回执、继续下一个”语义）。

### P3-G5 审批 fail-closed（P3.3，G5 审批部分）

只改 `agent/chatadapter/src/adapter.go` + 新增 `approval_test.go`；不改 agent 核心、chat 引擎语义、
主仓源码。拒绝复用既有 `ToolOutcome=denied` / `EventToolDenied` 通道。

**API**

```go
type ApprovalRequest struct {
    TurnID, CallID, Tool, Arguments string
    Actor                           agent.Actor
}
type ApprovalDecision string // ApprovalAllowOnce = "allowed-once"; ApprovalDeny = "deny"
// 只有 allowed-once 放行；nil/其它值/error 一律 deny（fail-closed）。
type ApprovalFunc func(ctx context.Context, req ApprovalRequest) (ApprovalDecision, error)

type Config struct {
    // …
    Approval        ApprovalFunc
    RequireApproval func(tool string) bool // nil = 不需要审批
}
```

**Dispatch 顺序与 fail-closed 分支**

1. `policy.Check(call.Name)`（G7）：拒绝 → reason `tool_denied`，**不触发审批**（policy 优先）。
2. 审批 gate，仅当 `requireApproval != nil && requireApproval(call.Name)`：
   - `Approval == nil` → deny，reason `approval_unavailable`；
   - `ApprovalFunc` 返回 error → deny，reason `approval_error`（**不向上返回 error**，引擎继续）；
   - `allowed-once` → 放行（只对本次调用，不记忆选择）；
   - `deny` / 空值 / 未知值 → deny，reason `approval_denied`。
3. `normalizeTaskCall` → `inner.Dispatch`；两条拒绝路径都不会调用 inner。

拒绝统一收口 `toolInvoker.deny`：发 `ToolCallState{CallID, Name, Phase:settled, Outcome:denied,
Reason:<reason>, CancelMode:none}`，返回 `chat.ToolOutcome{Result: chat.ToolResult{CallID,
IsError:true, Content:"{\"ok\":false,\"error\":\"<reason>\"}"}}`。适配器不 panic、不在 publish 路径阻塞；
`ApprovalFunc` 的阻塞只发生在工具执行 goroutine（引擎的 Dispatch 调用点）。

**事件**：Chat 收到 settled/denied 后发 `tool_call_denied`（payload=ToolCallState，含 Name/Reason），
不发 `tool_call_ended`；`state_changed{scope:"tool",to:"settled"}` 的 reason 按既有 core 逻辑固定为
`tool_denied`，审批原因码保留在 denied 事件 payload 与工具回执里。

**宿主职责**：审批可由宿主用 Ask UI / MQ 实现并可阻塞；适配器不直接创建 Chat Ask（避免双重状态源），
拒绝走统一 `ToolDenied` → Chat `EventToolDenied`。

**测试**

- `TestApprovalNilFailsClosed`：require=true 且 Approval=nil → denied/approval_unavailable，inner=0，轮继续到 final。
- `TestApprovalDeny`：显式 deny → denied/approval_denied。
- `TestApprovalAllowOnce`：allowed-once → inner=1，成功结果；审批请求的 TurnID/CallID/Tool/Arguments/Actor 完整。
- `TestApprovalErrorDenies`：ApprovalFunc 返回 error → denied/approval_error，`TurnResult.Err` 为空。
- `TestApprovalOnlyWhenRequired`：require=false → Approval 零调用，inner 正常执行。
- `TestApprovalAfterPolicyDeny`：policy deny + require=true → Approval 零调用，reason 保持 tool_denied。
- `TestApprovalDeniedEventAndUpdate`：更新流含 Name=deploy/Outcome=denied；Chat 发一条
  `tool_call_denied`（payload 含 Name/Reason）、零条 `tool_call_ended`；快照 inflight 保留 denied 终态。

回跑命令（2026-11-25，全绿）：

```text
cd agent/chatadapter/src && gofmt -w adapter.go approval_test.go && go vet ./... && go test -count=1 -race ./...
cd agent/chatadapter/src && go test -count=5 -race -run 'TestApproval' .
cd agent/src && go test -count=1 -race ./...
cd agent/parity/src && go test -count=1 -race ./...
```

**parity 影响**：`Approval`/`RequireApproval` 均为 nil 时行为与 P3.4 完全一致（不新增 update/事件）；
parity 只差分 Messages/Turn 终态，本变更不进入其默认路径。

## P5（便捷层 / 测试）

| 项 | 契约 | 差异/设计依据 | 测试 | 状态 |
| --- | --- | --- | --- | --- |
| P5-G12 | 同步便捷层：`Chat.Ask / RunOnce / WaitTurn / WaitIdle` 全部由公开事件流（`Subscribe/SubscribeFrom/Snapshot`）实现，只用订阅通道 + ctx 等待；不新增轮询 goroutine，不改变 Chat 状态机/事件序列/内核零 wait 语义 | 无（公开 API 外层观察者；§4.3、G12） | `TestAskReturnsReply`、`TestAskTurnFailed`、`TestAskQueuedBehindBusy`、`TestAskContextCancel`、`TestWaitTurnCompletedImmediate`、`TestWaitTurnRunning`、`TestWaitTurnUnknown`、`TestWaitIdle`、`TestRunOnceAlias`（`-race -count=5`） | 已覆盖 |
| P5-G20 | 迟到/重复工具回执：turn 已收口、turn 不匹配、同轮重复 `call_id`、已 settle 的回执一律丢弃，只发 `error{scope:"tool",code:"late_result"}` 且不改任何状态（终态不可翻转）；插话抢占的 Chat 级事件前缀固定 | 无（§7、§12；`EventError` 载荷新增 `RuntimeError`） | `TestLateToolResultIsDropped`、`TestLateToolResultAfterTurnDone`、`TestInsertPreemptionEventSequence`（`-race`） | 已覆盖 |
| P5-G21 | GroupPolicy 纯决策：`Next(GroupState) GroupDecision` 只读输入（Targets/Mentions/Policy/Cursor），不读写 Chat、不发事件、不阻塞；Chat 保存并回填 `NextCursor`；`Config.GroupPolicy` 可注入，nil → `DefaultGroupPolicy()`（mention > first/mention/round_robin，与旧行为一致）；非法 Index 回退 0 | 无（§5.9；新增公开端口，additive） | `TestDefaultGroupPolicyPureAndDeterministic`、`TestGroupPolicyInjectionAndCursorFeedback`、`TestGroupPolicyInvalidIndexFallsBackToFirst` + 既有群聊用例 | 已覆盖 |
| P5-G22 | conformance 回放基线：Store 事件日志即录制；按 Seq 折叠 `state_changed`（From 必须接上一条 To），终值与 Snapshot 权威投影逐项对账；同一脚本重跑两次，归一化转移序列逐条相同；场景覆盖状态机/重试/模式转换+群聊/插话抢占 | 无（§12 G9；tool 初始阶段若不是合法 pending 后继则只由 Inflight 投影承载，不进 state_changed） | `TestConformanceReplayStateMachine`、`TestConformanceReplayRetry`、`TestConformanceReplayModeTransitionsAndGroup`、`TestConformanceReplayInsertPreemption`、`TestConformanceReplayDeterminism` | 已覆盖 |

### P5-G12 同步便捷层（P5.2）

**API**（`agent/src/sync.go`；`Reply` 同文件定义）

```go
type Reply struct { TurnID string; Status TurnStatus; Text string; Messages []Message }
var ErrTurnInterrupted, ErrTurnFailed, ErrTurnGone error
func (c *Chat) Ask(ctx context.Context, m Message) (Reply, error)
func (c *Chat) RunOnce(ctx context.Context, m Message) (Reply, error) // = Ask
func (c *Chat) WaitTurn(ctx context.Context, turnID string) (TurnState, error)
func (c *Chat) WaitIdle(ctx context.Context) error
```

**Ask 流程与事件过滤**

- 先 `Subscribe()`（从当前 seq 起），再 `Send`；空 `Message.ID` 由 Ask 生成唯一 ID 用于关联。
- `Send` 同步拒绝（`Receipt.Accepted=false`）→ 关闭订阅并返回 `send rejected (code): reason`；loop 内异步拒绝（`command_rejected` 同 `CommandID`）同样返回错误。
- 目标轮 = Send 之后的 `turn_started`（同一 Chat 同时只有一个 active 轮），并用触发消息的 `message_committed` ID 做强校正；`turn_started` 之前已在飞的轮的终态一律跳过。
- `Reply.Messages` 只收集该 `TurnID` 的 `message_committed`（assistant/tool/user 插话），触发消息自身被显式排除；`Text` 取该轮最后一条非空 `RoleAssistant` 文本。
- 终态：`turn_completed → (Reply,nil)`、`turn_interrupted → (Reply,ErrTurnInterrupted)`、`turn_failed → (Reply,ErrTurnFailed)`，`Status` 用事件载荷 `status`（缺失时按事件类型回退）。

**lag / 订阅关闭**

- 通道关闭或收到 `event_lagged` 时先用 `Snapshot` 回查该轮终态；已终态立即返回（Text 为空时从快照历史兜底）。
- 未终态则 `SubscribeFrom(lastSeq)` 重建一次（只重建 1 次，按非空 `Message.ID` 去重防止重复收集）；再次失败返回明确的 `event stream closed before turn finished`。
- `emit` 是“先 deliver、后 publishSnapshot”，因此 `chat_idle` 事件也用于补一次快照确认（WaitTurn）/直接视为空闲权威信号（WaitIdle），避免时序窗口导致挂起。

**ctx 语义**：所有等待都是 `select { ctx.Done(); sub.C }`；取消/到期返回 `ctx.Err()` 并关闭订阅。`WaitTurn` 对未知轮不主动报 `ErrTurnGone`，以 ctx 为上限（轮可能仍在 queued 尚未开轮）；空 turnID 才返回 `ErrTurnGone`。`WaitTurn` 终态映射：complete/incomplete/superseded → nil，interrupted → `ErrTurnInterrupted`，error → `ErrTurnFailed`。

**WaitIdle**：快照已 Idle 立即返回；否则订阅，收到 `chat_idle` 或任何事件后快照变为 Idle 即返回；ctx 取消返回 `ctx.Err()`。

**边界**：这些方法是纯观察者，**禁止在 Chat loop / Runner / OnUpdate 回调内调用**（会阻塞 loop）；`Reply.Messages` 不是权威历史（权威仍是 `Snapshot.Messages`），且不含触发消息。`Insert` 投递会加入当前 active 轮而不是新开轮，此时“目标轮”关联不保证，建议 Ask 使用默认/queue 投递。

回跑命令（2026-11-25，全绿）：

```text
cd agent/src && gofmt -w sync.go sync_test.go && go vet ./... && go test -count=1 -race -timeout 120s ./...
cd agent/src && go test -count=5 -race -run 'TestAskReturnsReply|TestAskTurnFailed|TestAskQueuedBehindBusy|TestAskContextCancel|TestWaitTurnCompletedImmediate|TestWaitTurnRunning|TestWaitTurnUnknown|TestWaitIdle|TestRunOnceAlias' .
cd agent/chatadapter/src && go test -count=1 -race ./...
cd agent/parity/src && go test -count=1 -race ./...
```

**parity 影响**：无。便捷层只在调用方显式调用时订阅事件，不进入任何默认执行路径；Chat 状态机、事件顺序与 Store 写入均不变。

### P5-G20 迟到/重复工具回执 + 插话抢占事件序列（P5.3）

**载荷**（`agent/src/types.go`）

```go
const CodeLateResult = "late_result"
type RuntimeError struct { Scope, Code, Message, TurnID, CallID string } // error 事件标准载荷
```

**丢弃规则**（`Chat.handleToolResult`，只发 `error{scope:"tool",code:"late_result"}`，无 `state_changed`/`message_committed`、不投递给 Runner）：

1. `active < 0`：turn 已收口（含只带空 `turnID` 的迟到回执）。
2. `turnID != "" && turnID != activeTurn`：回执发给了旧轮（原 `stale_actor` 归并为 `late_result`）。
3. 同轮重复 `call_id`：`Chat.toolResults` 记录本轮已投递回执，每开新轮重置（`call_id` 只在本轮内唯一）。
4. 该 `call_id` 在 `Inflight` 里已 `settled`（可能由 task/ask/stop 路径先收口）：终态不可翻转。

`RuntimeError.TurnID` 对“turn 已收口”为空（无 active 轮可关联），`CallID` 恒为被丢弃的调用 ID。

**插话抢占（waiting + interruptible）Chat 级固定序列**

```text
tool_call_waiting
→ tool_call_interrupted{reason:"insert",resumable:true}
→ inbox_changed{status:"inserted"}
→ inbox_changed{status:"consumed"}
→ state_changed{scope:"tool",to:"settled",reason:"insert"}
→ tool_call_ended
→ message_committed(insert) … message_committed(assistant) → turn_completed
```

差异说明：§12 旧引擎逐帧提交，`message_committed(insert)` 出现在 `tool_call_ended` 之前；新内核按“结果即消息”在轮末统一提交本轮新增消息（insert 与 assistant 同批、顺序保持 assistant 历史相对顺序不变），因此 conformance 断言 `tool_call_ended` 之后、`turn_completed` 之前提交 insert。抢占只发生一次 `tool_call_interrupted`、不再产生第二个 `tool_call_waiting`，也不伪造 `cancelled/interrupted` 终态。

回跑命令（2026-11-25，全绿）：

```text
cd agent/src && gofmt -w types.go chat.go late_result_test.go && go vet ./... && go test -count=1 -race -timeout 600s ./...
cd agent/src && go test -count=5 -race -run 'TestLateToolResultIsDropped|TestLateToolResultAfterTurnDone|TestInsertPreemptionEventSequence' .
```

**parity 影响**：仅影响迟到/重复回执（此前是静默 `target_gone` 拒绝或重复投递）；正常 waiting→result 路径的事件序列、状态转移与消息提交不变。

### P5-G21 GroupPolicy 纯决策（P5.1）

**端口**（`agent/src/group.go`）

```go
type GroupState struct { Targets []Target; Mentions []string; Policy string; Cursor int }
type GroupDecision struct { Index, NextCursor int }
type GroupPolicy interface { Next(GroupState) GroupDecision }
type GroupPolicyFunc func(GroupState) GroupDecision // 函数适配器；nil → 内置策略
func DefaultGroupPolicy() GroupPolicy
```

**契约与接线**

- `Next` 是纯函数：只读 `GroupState`；相同输入必须相同输出；不读写 Chat、不发事件、不阻塞；实现不得持有跨轮可变状态。
- Chat 在 `resolveActor` 内调用策略，`c.groupIdx` 只作为输入并回填 `NextCursor`（游标推进留在 loop 内，策略无副作用）。
- `Config.GroupPolicy` 可注入（nil → `DefaultGroupPolicy()`）；`ChatOptions.Group.Policy` 原样传入 `GroupState.Policy`。
- 内置策略保持旧行为：显式 mention（agent 或 role）优先且不推进游标；无 mention 时 first/mention → 0，round_robin → `Cursor % N` 且 `NextCursor = Cursor+1`；单目标恒 0；空集 −1。
- 非法 `Index`（越界/空集）由 Chat 告警并回退到 0；策略错误不得让 loop panic 或跳过开轮。

**测试**：表驱动纯性/确定性（round_robin 跨周期、mention、first、mention-policy、单目标、空集、负游标）；注入自定义策略验证每轮固定发言者 + `Cursor` 回填（0 → 10）；非法下标回退 p1；既有 `TestGroupRoundRobinSelectsNextSpeaker`、mention/成员交接/任务转交用例全绿。

回跑命令（2026-11-25，全绿）：

```text
cd agent/src && gofmt -w group.go group_test.go chat.go types.go && go vet ./... && go test -count=1 -race -timeout 600s . 
cd agent/src && go test -count=5 -race -run 'TestDefaultGroupPolicyPureAndDeterministic|TestGroupPolicyInjectionAndCursorFeedback|TestGroupPolicyInvalidIndexFallsBackToFirst' .
```

**parity 影响**：默认策略与旧 `resolveActor` 的决策等价（mention > policy > round_robin/游标）；仅新增可注入端口与纯性约束，事件序列/状态/持久化不变。

### P5-G22 conformance 回放基线（P5.4）

**录制**：Store 事件日志（`LoadedChat.Events`）就是录制，不引入第二格式；每轮脚本化 Runner + MemoryStore 产生 `state_changed` 链。

**回放器**（`agent/src/replay_test.go`，测试内实现，不改生产路径）

1. 按 Seq 解析 `state_changed{scope,id,from,to,reason,attempt}`，key=(scope,id)。
2. 链连续性：非首条事件的 `From` 必须等于同 key 上一条的 `To`（首条允许任意 From，含空）。
3. 终值对账：折叠终值必须等于 Snapshot 权威投影——`chat`=Chat.Status、`turn`=各 Turn.Status、`retry`=Retry.Phase、`tool`=各 Turn.Inflight 最后 Phase、`task`=Task.Status、`ask`=Ask.Status、`member`=Member.Status。
4. 确定性：同一脚本跑两次，把 turn/step/retry 的 turnID 与 chatID 归一化后，转移序列必须逐条相同。

**场景**

| 场景 | 覆盖 | 断言 |
| --- | --- | --- |
| `TestConformanceReplayStateMachine` | step/tool/task/ask/turn/chat 全对象 | 链连续 + 投影对账 + ask pending→answered |
| `TestConformanceReplayRetry` | retry scheduled→succeeded、Turn retrying→running | 链中出现 `turn:pending→running`、`running→retrying`、`retry:""→scheduled`、`retrying→running`、`scheduled→succeeded`、`running→complete` |
| `TestConformanceReplayModeTransitionsAndGroup` | single→group→single、round_robin、成员 busy/active | 两条 `mode_changed`（single→group、group→single）+ 三轮发言者 p1/p2/p1 + 投影对账 |
| `TestConformanceReplayInsertPreemption` | waiting + interruptible 插话抢占 | 工具 phase 只走 waiting→settled（不伪造第二 waiting/终态）+ 插话消息落历史 |
| `TestConformanceReplayDeterminism` | 相同脚本双跑 | 归一化 `state_changed` 序列逐条相等 |

**已知边界**：Runner 第一次上报的阶段若不是 `pending` 的合法后继（例如直接报 `waiting`，未先 `dispatched`），转移表不允许 `pending→waiting`，因此该初始阶段只存在于 `Inflight` 投影，不产生 `state_changed`；回放对账仍以最终投影为准。`step` scope 的 ID 是 turnID（同轮多 step 共享 key），因此只校验链连续，不对账到具体 step。

回跑命令（2026-11-25，全绿）：

```text
cd agent/src && gofmt -w replay_test.go && go vet ./... && go test -count=1 -race -timeout 600s ./...
cd agent/src && go test -count=3 -race -run 'TestConformanceReplay' .
```

**parity 影响**：无。回放器只在测试内读取 Store 事件日志；生产事件/状态/持久化未改。

## P4（删除 / 导出面）

| 项 | 契约 | 差异/设计依据 | 测试 | 状态 |
| --- | --- | --- | --- | --- |
| P4-G23 | agent 根包零外部依赖：`go list -deps ./...` 只允许标准库 + 本模块自身包；内核与 `internal/run` 不得依赖 `runpub`；根包公开标识符（type/func/method/const/var）必须与 `testdata/public_api.txt` 完全一致，新增/删除需显式更新并 review | §7 G9/§12；与 chat 组件 `deps_ci_test.go` 同口径 | `TestDepsCIZeroExternal`、`TestDepsCICoreDoesNotImportRunpub`、`TestPublicAPISurface` | agent 侧已覆盖；主仓导出面待 P4.1/P4.2 |
| P4.1 | 删除主仓旧执行编排（chat.Engine 执行路径 + engine 端口 + 灰度开关） | 依赖 P3.2 生产切换 | 主仓全量 `./server`（唯一执行路径）+ GUI e2e 115 PASS/0 FAIL | 已完成（宿主会话队列/重试/群聊调度保留为驱动适配器，见下） |
| P4.2 | 删除 chat 过渡 API | 用户批准立即执行（2026-11-26） | 已删除：`chat/src/{engine,turnstate,lifecycle}.go` 与引擎测试、`chatadapter` 整包、`agent/parity` 整模块、主仓 `agentshadow_*` 测试、引擎专用端口（ContextProvider/TurnStore/Inbox/Clock/EventSink/Lifecycle）；`chat` 仅剩数据/端口契约（`contract.go`/`types.go`/`ports.go`）；`chat/src`、`agent/src` `-race` 绿；主仓 `llm/server` plain/split + L2 llm 绿；GUI e2e 复跑见快照 | 已完成 |

### P4-G23 依赖守卫与导出白名单（P4.3，agent 侧）

**依赖守卫**（`agent/src/deps_ci_test.go`）

- `TestDepsCIZeroExternal`：对 `./...` 跑 `go list -deps`，任何带域名的 import 若不属于 `github.com/lsong98sh/chonkpilot-agent/agent` 自身即失败（当前依赖集 = 标准库 + `agent`、`agent/internal/run`、`agent/runpub`）。
- `TestDepsCICoreDoesNotImportRunpub`：根包 `.` 与 `./internal/run` 的依赖图不得出现 `runpub`，保持“公开包装 → internal → 根包”单向依赖。
- `go` 不在 PATH 时 Skip 并打印原因，不伪造通过。

**导出面白名单**（`agent/src/publicapi_test.go` + `agent/src/testdata/public_api.txt`）

- 解析根包全部非测试 Go 文件，收集导出 type/func/method/const/var（409 项，排序后逐条比较）；字段与结构标签不在白名单内（由公开 API 文档 + review 约束）。
- 有意增删 API：`UPDATE_PUBLIC_API=1 go test -run TestPublicAPISurface .`，然后人工 review golden diff。
- `runpub` / `internal/run` 是独立包，不在此白名单；`runpub` 新增 `Factory(build)` 公开构造（按轮绑定 Step/Tools），由 `TestRunpubFactoryBuildsPerTurn` 覆盖（每轮一次 build、实例不复用、nil build 首次执行报缺 Step）。

回跑命令（2026-11-25，全绿）：

```text
cd agent/src && gofmt -w deps_ci_test.go publicapi_test.go runpub/internal_runner.go internal_runner_test.go && go vet ./...
cd agent/src && go test -count=1 -race -run 'TestDepsCI|TestPublicAPISurface|TestRunpubFactory' .
cd agent/src && go test -count=1 -race -timeout 600s ./...
```

**parity 影响**：无生产代码变更；仅新增测试与 runpub 便利构造。

## 决策记录（2026-11-26 更新）

P3.2 的架构选择已定；P4.2 **已由用户批准并执行删除**（2026-11-26）。无待决策项：

1. **P3.2 生产 cutover（`llm/server` → 新运行时）**
   - 已决策/已落地：增量输出走**瞬态观察通道**（P3-G24，不进事件日志/不占 Seq），避免逐 token 持久化；Step/Tool 适配器与旧/新影子双跑已完成（“P3.2 执行适配器”）。
   - 存储归属（选择）：Chat 运行时事件/快照存 `agentstore`（bbolt）；data DB 作为 UI/查询投影，由 Chat `message_committed` 事件镜像消息行（双写窗口内以 Chat 快照为权威、data 行可重建）。
   - 现状（P4.1/P4.2 后）：生产唯一执行路径 = `llm/server.runAgentLoop` → `agentTurn` → `internal/run`；旧 `chat.Engine`/`runEngineLoop`/engine inbox 与 `chat` 过渡执行面（含 chatadapter/parity 双跑）均已删除；`chat` 包只保留生产在用的数据/端口契约。
   - 剩余实现（已全部完成）：parity 缺口清零；GUI e2e 全量 115 PASS/0 FAIL/1 SKIP；生产入口 `appwire` 已默认 `AgentRuntime=on`（见下）。
   **已完成**：Step/Tool 适配器 + 影子双跑（第一层）；`agentTurn` 单轮桥（第二层，Chat+History+回调面）；见对应章节。
2. **P4.2 删除 chat 过渡 API（已执行，2026-11-26）**：`chat.Engine` 执行面（engine/turnstate/lifecycle）、引擎专用端口、`chatadapter`、`agent/parity` 双跑基线、主仓 `agentshadow_*` 测试均已删除；`chat` 包仅保留生产在用的数据/端口契约（`Message`/`ToolCall`/`ToolSpec`/`ToolResult`/`StepEvent`/`Usage`/`InboxItem`、`StepRequest`/`StepOptions`/`TurnResult`/`ToolCallRecord`/`ErrMaxSteps`、`LLMClient`/`ToolInvoker`/`ToolCatalog`）。覆盖改由 agent 状态/conformance/store 测试 + 全量 GUI e2e 承担；迁移说明见 `chat/doc/design.md` 顶部与 `chat/doc.go`。P3.1/P3.2/P4.1/P4.3/P5 与全部验收项已通过（见“验收进度快照”）。

## 执行顺序

1. 用 `chatadapter` 把 P0 场景跑通，旧 `chat` 测试作为行为契约回跑。
2. 同一脚本双跑旧路径与新路径，diff canonical trace；白名单外差异即失败。
3. P0 全绿 → 才允许在主仓切换一个调用点（影子/灰度）。
4. P1 按编排模块逐块迁移，每块先补矩阵行再写代码。

## 当前已跑通

```text
agent/src              go test -race  ok（核心 loop/状态/store/事件 + 宿主按 ID 路由）
```

P0 遗留差异（均为引擎内部/持久化边界，不阻断基础切换）：

- F-INSERT-02 插入深度：由 `chat.Engine` 内部 `maxInsertDepth` 处理；适配器完整委托，Chat 侧无独立逻辑。未单独双跑。
- F-TOOL-03 pending 无 Inbox：新 Chat 恒注入 `TurnInput`，因此“无 Inbox 的 pending 立即返回”这一引擎独立用法在新模式下不存在；生产语义（有 Inbox）一致。
- F-PERSIST-01 pending 行持久化：resume 保留 interrupted turn 的 Inflight；悬空调用对账与缺失回执补齐由 P1 F-RECOVER-02 覆盖（settled 项保留审计、二次 resume 幂等）。
- F-INBOX-05 批量插入/同轮合并：批量由 `chat.Engine` 的 `consumeInsertBatch` 承担；连续到达的 insert 是否同帧取决于到达时序，未逐项双跑（旧模式同样依赖到达时序）。

## P0 验收结论

P0 的主干行为（send/tool/pending/insert/stop/部分文本/auto-continue/retry 映射/error/max-steps/hook 顺序与 drop/fail/inbox CRUD/同轮合并/resume 基础/迟到事件）已有双跑或等价测试。

剩余项只有三类：  
1. 引擎内部边界（插入深度、批量插入时序）——适配器委托，不重写；  
2. 新架构有意差异（Chat 恒有 TurnInput，“pending 无 Inbox”不存在）；  
3. pending 结果重放——明确放在 P1 F-RECOVER-02。

因此 **P0 可以关闭，进入 P1**；切换主仓前仍建议按矩阵跑一遍影子 diff。

## P1 验收结论

P1 的编排模块（ask / task 等待与投影 / 群聊交接与任务转移 / 高级恢复 / 宿主桥接 / 上下文与 LLM 路由 / 异步 detach）均已实现并有测试。全量回跑（2026-11-25）：

```text
agent/src              go vet + go test -race   ok
```

P1 有意边界（不是运行时缺口）：

1. **ask 答案投递**：与生产 `handler_ask.go` 对齐——答案不回填 tool-result，而是作为后续用户消息（`queue_only`）投递；绑定等待调用只收到历史占位文案。turn 已结束/无绑定调用时，答案直接起下一轮。超时仍以失败回执收口，不自动生成答复（宿主可自行注入）。
2. **tasktree**：建树/派发/级联取消归宿主工具层；运行时只做 `TaskState` 投影、`TaskCancel`、终态回执的按 ID 路由。
3. **工具异步四模式**：sync/async/auto/manual 的策略与真实执行解绑归宿主 `ToolInvoker`；运行时负责 pending/detach/cancel 的状态投影与续轮，适配器原样转发 Cancel/Detach。
4. **图片/vision**：`agent.Message` 契约不含图片分块；vision 回退属于 LLM 路由层，宿主在 `ContextBuilder`/`LLMFor` 中处理。
5. **主仓切换**（2026-11-26 已完成，见 P3.2/P4.1）：新运行时已接入 `llm/server`（`runAgentLoop` → `agentTurn`）；`chat.Engine` 执行路径已删除。

## task_status 的边界

- 通用可中断等待（waiting + Interruptible + Turn 派生）已由 agent 核心与 adapter 的 Pending 映射覆盖。
- **P1 已接线**：`chatadapter.TaskWaitConfig` 对 `task_status` 做两件事：
  1. 参数归一化：把 `timeout` 改写为 0，避免 task 插件内部阻塞轮询；
  2. 结果升级：工具返回 `{state:"running", task_id}` 时返回 `ToolOutcome{Pending:true}`，并上报
     `ToolWaiting{Kind:task}` + `TurnUpdateTask{Status:awaiting_task}`。
- 宿主仍需在任务终态时把结果路由回等待轮次：新运行时提供一条路径：
  1. `agent.Agent.SubmitTaskResult(taskID, content, isError)`（跨 Chat 按 taskID 定位，自动取 turn/call）；
  主仓 `onGatewayTaskDone` → 新运行时的 server 接线已完成（2026-11-26，P3.2/P4.1；`runAgentLoop` 内 `handleAsyncDone`/`SubmitToolResult` 分流）。
- Chat 已投影 `TaskState`（id/call_id/status/wait）到 `Snapshot.Tasks`；`TaskCancel(id)` 会把任务标
  cancelled，并向当前 Turn 投递取消结果使其继续。真实任务执行侧的 cancel 仍由宿主接入。
- task 插件本身未改，兼容旧模式的长轮询行为。

## P3 当前状态与 P3.1 接续计划（2026-11-25）

已收口并有测试：P3.1（内部 runner 可选接入，见下）、P3.3 审批 fail-closed、P3.4 工具策略收窄、P3.5 工具批次有界并发（默认串行）、P3.6 Stop 三态、P3.7 event_lagged、P3.8 成员交接/TranscriptPolicy/ReassignPolicy + Resume targets 修复、P3.9 state_changed/Retry/envelope、P3.10 Archive/Delete admission。

### P3.1 `internal/run` 下沉（状态：已覆盖（内部 runner 可选；默认执行器切换与 P3.2 待做））

目标：把 `chat.Engine` 的 turn/step/tool/pending/retry/auto-continue 主循环搬进 `agent/internal/run`，让 `agent.Chat` 默认由内部 runner 执行，`chatadapter` 退化为兼容层；验收要求 `chat.Inbox.Wait` / `awaitPendingResult` 这类“引擎内部逻辑等待”清零（Chat loop 本身已零等待）。

建议分步（每一步都保留旧路径，测试先行）：

1. [x] **骨架（已完成 2026-11-25）**：`agent/src/internal/run` 定义 `Runner`，复用 `agent.TurnRequest/TurnUpdate` 端口；先只实现单 step + 无工具 + 错误/取消，Agent/Config 增加可选的 `RunnerFactory`，默认仍用注入的 `TurnRunner`。用 parity 的 19 场景回归。
   - 落地：`internal/run/runner.go` 提供 `New(Config{Step})` → `agent.TurnRunner`；事件为 running → complete/failed/cancelled（Index 0），空回复不追加 assistant 消息，工具调用以 `ErrToolsUnsupported` 显式失败。**internal/run 骨架已完成；下一步工具循环。** 尚未接入 `Agent.Config`/`Chat`。
   - 步骤 2 已退休 `ErrToolsUnsupported`：工具调用不再让 turn 失败，见下条。
2. [x] **工具循环（已完成 2026-11-25）**：`internal/run` 的 `RunTurn` 改为 step ↔ tool 循环，只改 `internal/run`（未接线 `Agent.Config`/`Chat`、未动 chatadapter/parity/主仓）。
   - **API**：`Config{Step StepFunc, Tools ToolExecutor, MaxSteps int}`（`MaxSteps<=0` → 16）；`ToolOutcome{Content, IsError, Pending}`；`ToolExecutor.Dispatch(ctx, call) (ToolOutcome, error)`；新增导出错误 `ErrMaxSteps` / `ErrStopped` / `ErrNoInput`。
   - **循环**：`msgs = copy(req.Messages)` 为轮内上下文，`out` 只装本轮新增；每步先查上限（超限返回 `ErrMaxSteps`，保留已产生消息）→ emit step `running(Index)` → Step（Messages 副本、Tools=req.Tools）→ 累加 Usage → 非空 assistant 追加 msgs/out → emit step `complete(Index)`。无 ToolCalls 即返回 `TurnResult{Messages: out, Usage: 累计}`；否则逐个 call 串行处理后再进入下一步。Step 错误/取消沿用步骤 1：`running → failed/cancelled`，返回 `out + Err`。
   - **同步工具**：每个 call 先 emit tool `running{CallID, Name, CancelMode: cooperative}`；`Tools==nil` 合成 `[no tool executor]` / settled(error)，继续下一个 call；`Dispatch` err（且 ctx 未结束）以 `err.Error()` 为回执正文、settled(error)；正常结果 settled(done/error)，然后 append `Message{RoleTool, ToolCallID: call.ID, Text: content}`。执行与回填严格按模型给出的 call 顺序（串行，不并发）。
   - **Pending**：`outcome.Pending` → emit tool `waiting{Wait{kind: result, ref: call.ID}, interruptible: true, cancel_mode: cooperative}`，随后在 **runner goroutine** 内阻塞读 `req.Input`（Chat loop 只负责投递，不阻塞）：`TurnInputToolResult`（`nil` 跳过；CallID 不匹配则忽略继续等——后发先至由上层处理，本步不做 heldResults；CallID 为空视作本 call）→ settled(done/error) + tool 消息；`TurnInputStop` → settled(cancelled, reason) 并返回 `ErrStopped`（不伪造 complete，不补 tool 行）；ctx 取消 → settled(interrupted) 并返回 `ctx.Err`；通道关闭 → 同 Stop 语义（有 ctx 错误时以 ctx 为准）；`req.Input==nil` → settled(interrupted) + `ErrNoInput`（不永久挂起）；`TurnInputMessage` **本步忽略**（不 append、不 ack）。
   - **仍未做（步骤 3 边界）**：`TurnInputMessage`（插话）未消费、`TurnRequest.Insert` 未处理、ask 创建/`TurnUpdateAsk`、task poll、retry/auto-continue 未接管；runner 不写 Store/事件、不改 `req.Messages`。本步不接入默认执行路径。
   - **测试**：`internal/run/tool_loop_test.go` 覆盖同步、多 call 顺序、工具错误继续、Pending 回执、Pending Stop、Pending ctx 取消（无泄漏）、无 executor、MaxSteps、nil Input；pending 用例用带缓冲 channel/超时保护，`-race -count=5` 全绿。
3. [x] **插话（已完成 2026-11-25）**：`internal/run` 直接消费 `TurnInputMessage`（含 Pending 等待期间与每个步边界），`TurnInputStop`/通道关闭在步边界立即收口；只改 `internal/run` 与本文档（未接线 `Agent.Config`/`Chat`、未动 chatadapter/parity/主仓）。
   - **步边界排空**：每次调用 Step 之前（含第一步）非阻塞 drain `req.Input`，不等待、不改变 Step 执行路径。`TurnInputMessage` → 进入 `msgs`/`out`；`TurnInputStop` → 返回 `ErrStopped`（保留已产生 out，**不伪造 step 事件**）；通道关闭（无 pending）→ ctx 已结束取 ctx 错误，否则 `ErrStopped`；步边界出现的 `TurnInputToolResult` 无等待调用时忽略（回执时序由上层保证，仍不做 heldResults）。
   - **消费语义**：`consumeMessage` 只认 `Kind==message` 且正文 trim 后非空；空白正文忽略（不 append、不 ack）。有效插话按 `Message.ID` 去重（`ID==""` 不参与）防 durable 重放重复，重复时仍发 ack。`Delivery/Strict/Request` 原样保留（值拷贝）。
   - **inbox ack**：每条被消费的用户消息恰好发一次 `TurnUpdate{Kind: inbox, InboxID, InboxStatus: consumed}`（在 append 前后稳定一次）；工具回执/Stop 不发 ack；Chat 侧 inbox 状态仍由 Chat 自己处理（inserted → consumed，未 ack 的 inserted 在轮结束时退回 queued）。
   - **Pending 等待**：await 循环内 `TurnInputMessage` → 消费后**继续等待**工具回执，顺序为 assistant tool_call → user 插话 → tool 回执 → 下一步；空白/重复继续等；`TurnInputStop`/ctx 取消沿用步骤 2 语义。
   - **仍未接管（步骤 4/后续）**：runner 主动创建 ask（`TurnUpdateAsk` 仍由 Chat/宿主投递回执，本步不实现）、task poll、retry/auto-continue；`TurnRequest.Insert`、Store/事件仍由 Chat 负责。
   - **测试**：新增 `internal/run/insert_test.go`（Pending 中插话的 out/StepRequest 顺序 + ack 恰一次、步边界插话进入下一步、空白忽略、同 ID 去重仍双 ack、步边界 Stop、边界通道关闭），带缓冲 channel + 2s 超时保护；步骤 2 的 Pending 用例改为在 waiting 时投递（预置输入会被步边界 drain 消费）；`-race -count=5` 与全量 `-race` 全绿。
4. [x] **finish/auto-continue/retry 上报（已完成 2026-11-25）**：`internal/run` 按 `StepReply.Finish` 收口并支持同轮自动续写，把 `StepReply.Retry` 上报给 Chat；只改 `internal/run` 与本文档（未接线 `Agent.Config`/`Chat`、未动 chatadapter/parity/主仓）。
   - **API**：`StepReply` 增加 `Finish string`（`""`/`FinishStop`/`FinishLength`/`FinishError`）与可选 `Retry *agent.RetryState`；`Config` 增加 `AutoContinue bool` / `AutoContinueMax int`（<=0 = 不续写，即使开关为 true）/ `AutoContinueDelay time.Duration`（<=0 = 不等待）；新增导出错误 `ErrIncomplete` 与常量 `ContinuePrompt = "继续"`。
   - **finish=error**：已追加的 partial assistant 保留在 out，**只发** `step failed(Reason=run: finish=error)`（complete 是终态、不可再转 failed，故不先发 complete），返回 `TurnResult{Messages: out, Usage, Err: "run: finish=error"}` + 同名 error（包内 `errFinishError`）。
   - **finish=length**：先 `step complete`；`AutoContinue && AutoContinueMax>0 && continues<AutoContinueMax` 时 `continues++` → append `Message{RoleUser, Text: ContinuePrompt}` 到 msgs/out → `AutoContinueDelay>0` 时用 timer+select 的 ctx-aware 等待（`waitContinue`，不裸 sleep）→ **同一 turn** 进入下一步（计入 `MaxSteps`）；否则返回 `TurnResult{Messages: out, Err: ErrIncomplete.Error()}` + `ErrIncomplete`。截断步的 tool calls 不派发（输出不完整，回执语义不可靠）。
   - **宽限期语义**：`waitContinue` 的出口仅 timer / ctx / Stop / 插话：`TurnInputMessage` → 消费（ack+append）后**立即**进入下一步（用户已介入，不空等满）；`TurnInputStop` → `ErrStopped`；通道关闭 → ctx 优先，否则 `ErrStopped`；ctx 取消 → `ctx.Err()`；无等待中调用时工具回执/未知输入忽略并继续等。取消/停止不伪造 step 终态事件，已产生消息全部保留。
   - **Retry 形状**：每步成功且 `Retry != nil` 时发**独立帧** `TurnUpdate{Retry: &copy}`（Kind 零值，按值拷贝防适配器后续改写）；`Chat.handleTurnUpdate` 在 Kind 分派之前先跑 `applyRetryUpdate`，因此能收到 `retry_scheduled/running/exhausted/succeeded` 与 `state_changed`，且不会重复发 step complete。上报先于 step 终态事件，保证 `maybeRetrySucceeded` 看到真实进展。**不实现**报文级重试/退避：RetryState 由 `StepFunc`（LLM 适配器）提供，runner 只上报，不 sleep、不重放 Step。
   - **仍未接管（步骤 5 及后续）**：default 执行器切换、runner 主动创建 ask、task poll、`TurnRequest.Insert`、Store/事件仍由 Chat 负责（步骤 5 只做可选接线）。
   - **测试**：新增 `internal/run/continue_test.go`（续写序列与 Step 上下文、预算用尽 → `ErrIncomplete`、关闭/预算 0/负预算不续写、`finish=error` → `StepFailed`、Retry 同帧上报与值拷贝、宽限期 ctx 取消不进入下一次 Step、宽限期 Stop 立即收口）；新用例 `-race -count=5`、`internal/run` 全量 `-race`、agent 全量 `-race`、chat/src、agent/src `-race` 全绿。
5. [x] **可选接线（已完成 2026-11-25）**：`Agent.Config.RunnerFactory` 接入 + 公开构造，默认仍走注入的 `Config.Runner`（chatadapter 旧宿主/回退）；未切默认路径、未动 chatadapter/parity/主仓。
   - **API**：`Config.RunnerFactory RunnerFactory`（`type RunnerFactory func(req TurnRequest) TurnRunner`）。每轮开轮时调用一次，**不缓存跨轮**（并发轮共享实例会互相踩踏，factory 应返回本轮新实例）；factory 不替换 `Chat.runner` 字段。
   - **公开构造**：新增公开子包 `agent/src/runpub`（`github.com/lsong98sh/chonkpilot-agent/agent/runpub`）：`StepFunc` / `StepRequest` / `StepReply` / `ToolOutcome` / `ToolExecutor` / `InternalRunnerConfig`（= `internal/run.Config`，字段随其自动跟随）别名 + `NewInternalRunner(cfg) TurnRunner`，并导出 `ErrStopped/ErrMaxSteps/ErrNoInput/ErrIncomplete`、`Finish*` 与 `ContinuePrompt`。主仓 import 该子包即可，无需（也不能）import `internal/run`。
   - **为什么不在根包**：`internal/run` 已 import 根包 `agent`（端口类型），根包反向 import 会形成 Go 导入环；因此公开入口放独立子包。`RunnerFactory` 本身只用根包类型，仍留在 `agent`。
   - **接线点**：`Chat.startTurnBatch` 构造 `TurnRequest` 后选择执行器 `runner := c.runner; if RunnerFactory != nil { if r := factory(req); r != nil { runner = r } }`，随后在 runner goroutine 中调用所选实例。`newChat` 仍按 `Config.Runner`/`noopRunner` 设置 `c.runner`。factory 返回的 runner 若返回 `ErrStopped`/ctx 取消，沿用现有 `handleTurnDone` 语义（stopping 优先、ctx 取消 → interrupted）。
   - **Fallback**：`RunnerFactory == nil` 或返回 `nil` → `Config.Runner`（无注入则 noopRunner），行为与旧运行时完全一致；chatadapter 仍是旧宿主/回退实现。
   - **后续已完成**（2026-11-26）：默认执行器切换（主仓 `llm/server.runAgentLoop` → `agentTurn` → `internal/run`）、runner 主动创建 ask、task poll、`TurnRequest.Insert` 消费、Store/事件归属（`agentstore`）均已接线；P3.2 cutover、P4.1 删除旧编排、P4.2 删除 chat 过渡 API 均已完成。
   - **测试**：`agent/src/internal_runner_test.go`（外部测试包 `agent_test`，避免 `agent_test → runpub → internal/run → agent` 的测试导入环）覆盖端到端工具循环（assistant/tool/assistant + step/tool 事件 + Task/Inbox 干净）、Pending 后 `SubmitToolResult` 续轮并把回执写入历史、Pending 中 `StrictInsert` 插话被消费并 ack（inbox 不残留、顺序 assistant→note→tool→assistant）、factory 返回 nil 回退 RecordingRunner、factory 为 nil 时旧路径不变、每轮 factory 收到各自 TurnID/Messages/Actor 且返回不同实例；`waitFor` 上限 2s，Pending 用带缓冲 channel + 2s 超时保护，`-race -count=5` 全绿。
6. **[x] 收尾（2026-11-26 完成）**：公开包装新增 `runpub.Factory(build func(TurnRequest) InternalRunnerConfig) RunnerFactory`，宿主按轮绑定 Step/Tools 时不再手写 factory；`agent/src` 增加依赖守卫与导出面白名单（见 P4-G23）。默认执行器切换、生产 cutover、P4.2 删除 chat 过渡 API 均已完成（生产唯一路径 = `llm/server.runAgentLoop` → `agentTurn` → `internal/run`）。

### P3-G24 流式增量瞬态通道（P3.2 前置，2026-11-25）

**为什么不用 Event**：Chat 的每个 Event 都分配 Seq 并写 Store + 快照；逐 token 事件会产生
“每 token 一次 bbolt 事件行 + 全量快照拷贝”的不可接受成本。因此增量单独走瞬态通道：
无 Seq、不写 Store、不参与 replay；权威文本仍由轮末 assistant Message 提交，消费者必须做
终态对账。

**API**（`agent/src/delta.go`）

```go
type MessageDelta struct { ChatID, TurnID string; Step int; Text, Reasoning string; Dropped uint64 }
type DeltaSubscription struct { C <-chan MessageDelta }
func (s *DeltaSubscription) Close()
func (c *Chat) SubscribeDeltas(buffer int) *DeltaSubscription // buffer<=0 → 64
// Runner 端口：
type TurnRequest struct { …; OnDelta func(MessageDelta) }
```

**语义**

- 每 Chat 一个 `deltaHub`，Runner goroutine 直接调用 `OnDelta`（不经 mailbox，不阻塞执行）。
- 扇出非阻塞：订阅者缓冲满 → 丢最旧一条；下一帧 `Dropped` = 自上次成功投递以来的累计丢帧数
  （消费方看到非零即应以最终消息重建文本，不拼接残缺增量）。
- `Close()` 幂等；Chat 收口（Delete/Shutdown）关闭全部未关闭订阅；关闭后 publish 静默丢弃。
- Chat 在 startTurnBatch 补齐 `ChatID/TurnID`；internal/run 用当前 step 序号补齐 `Step`。
- `MessageDelta` 是观察数据，**不进入 Snapshot.Messages/事件日志**；`TestDeltaStreamFillsIDsAndSkipsStore`
  断言事件日志无 `llm_delta`、`LoadedChat.Revision == Snapshot.Revision`。

**internal/run 侧**：`StepRequest.OnDelta func(StepDelta)`，`StepDelta{Text,Reasoning}`；StepFunc 在
单 step 内调用（可跨 goroutine，自行保证顺序），runner 转成 `agent.MessageDelta` 上报。

回跑命令（2026-11-25，全绿）：

```text
cd agent/src && gofmt -w delta.go delta_test.go chat.go types.go internal/run/runner.go runpub/internal_runner.go && go vet ./...
cd agent/src && go test -count=1 -race -run 'TestDelta|TestInternalRunnerForwardsDeltas' .
cd agent/src && go test -count=1 -race -timeout 600s ./...
```

**parity 影响**：无（新增可选通道；未配置 OnDelta 的 Runner 行为不变）。

### P3-G25 宿主嵌入历史与截断终态（P3.2 前置，2026-11-26）

**ChatOptions.History**

- 创建 Chat 时把宿主既有上下文（如 data DB 的 `tc.msgs()`）注入运行时：直写 `c.messages`，
  不建 inbox/不开轮、不发 `message_committed`，但随快照持久化并参与后续每轮上下文切片。
- `Resume`（Store 已有快照）忽略 History（快照权威）。
- 用途：P3.2 灰度时宿主可用“每会话/每轮 Chat + History”承接既有历史，而不必先迁移存储权威。

**TurnResult.Incomplete**

- internal/run 在 `finish=length` 且 `AutoContinue`/额度不允许续写时返回
  `TurnResult{Messages: partial, Err: "run: incomplete", Incomplete: true}`。
- Chat.handleTurnDone：非取消路径且 `Incomplete` → `TurnIncomplete` + `turn_completed{status:"incomplete"}`
  （不再误记为 `TurnError` / `turn_failed`）；已产生的 partial assistant 保留。
- 旧 Runner 不填 `Incomplete` → error/complete 推断不变（零行为变更）。

回跑命令（2026-11-26，全绿）：

```text
cd agent/src && gofmt -w chat.go types.go embed_test.go internal_runner_test.go && go vet ./...
cd agent/src && go test -count=1 -race -run 'TestChatHistorySeed|TestInternalRunnerIncompleteTurnStatus' .
cd agent/src && go test -count=1 -race -timeout 600s ./...
cd src/lib/llm && go test -count=1 -race -run 'TestDrainChatStep|TestChatStepRequest|TestAgentStepFunc|TestAgentToolExecutor|TestShadowInternal' ./server
```

**parity 影响**：History 未使用时零变化；Incomplete 仅影响 internal runner 的截断收口。

### P3.2 执行适配器（第一层，已完成 2026-11-26）

主仓 `src/lib/llm/server/agentexec.go`（未切生产路径）把 chat 端口接到内部执行器：

- **Step**：`newAgentStepFunc(chat.LLMClient, specs, instanceID, sessionID) runpub.StepFunc`
  - `runpub.StepRequest` → `chat.StepRequest`（消息内容/工具调用 JSON、工具名收窄、TurnID/Model）；
  - 流式聚合：`delta`/`reasoning` 同时累积进 `StepReply` 并转 `OnDelta`（瞬态）；`tool_call` 逐条收集，`done.ToolCalls` 优先（去重）；`done.Err` 上抛；`finish` 映射 stop/length/error，`interrupted` 明确报错；流在 done 前关闭 → 报错不伪造成功；
  - `chat.StepOptions.OnRetry` → `StepReply.Retry`（Attempt/Phase=scheduled/NextAt），供 Chat 发 retry_*；
  - usage 字段映射（Prompt/Completion/Total → Input/Output/Total）。
- **Tools**：`newAgentToolExecutor(chat.ToolInvoker) runpub.ToolExecutor`
  - `Pending=true` 立即返回（回执由宿主稍后投递）；同步结果带 Content/IsError；Dispatch 的 Go error 原样上抛。
- **边界**：`agent.Message` 不含 Reasoning/Meta，跨边界丢失（权威历史仍在 agent 快照）；生产异步工具结果必须投递到 `Chat.SubmitToolResult`（旧路径的 `engineInbox` 不适用）。

**测试**

- `agentexec_test.go`：流式聚合/增量顺序/usage/finish、closed-without-done、done error、interrupted、finish=error、消息与工具名转换、retry 回调、nil LLM/Invoker、Pending/同步/错误/Go error 的 ToolOutcome 映射。
- `agentshadow_internal_test.go`：旧 `chat.Engine` vs 新 `agent.Chat + internal/run + 本适配器` 的 canonical transcript 双跑——单步文本、tool_call→回执→final、Dispatch Go error→失败回执→final；工具派发次数与消息形状（assistant/tool/assistant）一致。

回跑命令（2026-11-26，全绿）：

```text
cd src/lib/llm && gofmt -w server/agentexec.go server/agentexec_test.go server/agentshadow_internal_test.go && go vet ./server
cd src/lib/llm && go test -count=1 -race -run 'TestDrainChatStep|TestChatStepRequest|TestAgentStepFunc|TestAgentToolExecutor|TestShadowInternal' ./server
cd src/lib/llm && go test -count=1 -timeout 600s ./server   # 130s, ok
```

### P3.2 agentTurn 桥（第二层，2026-11-26）

主仓 `src/lib/llm/server/agentturn.go`（仍未切生产路径）：

- **单轮装配**：每轮新建 `agent.Agent` + `Chat(StorageMemory, History=宿主既有上下文)`；`RunnerFactory` 用 internal/run，Step/Tool 走 `agentexec.go` 适配器；不复用跨轮（宿主仍持有 data DB 持久化与轮次生命周期）。
- **回调面**：
  - `OnAssistant(agent.Message) error`：模拟落库镜像；返回 error → 桥请求 `StopImmediate` 并以该错误收口（对齐旧路径 DB 错误即终态）；
  - `OnEvent(agent.Event)`：全部事件观察（宿主过滤 UI 帧）；
  - `OnDelta(agent.MessageDelta)`：流式文本/思维链（瞬态）；
  - `OnTerminal(status, reason)`：轮终态一次回调（complete/incomplete/error/interrupted）。
- **输入面**：`Run(ctx,userText)` 阻塞到终态并返回快照；`SubmitToolResult(callID,content,isErr)` 回投异步工具/ask 结果；`Insert(id,text)` 走 Chat 的插话投递（id 非空时同时作为 inbox item ID 供宿主镜像消费）；`Close()` 幂等释放。
- **终态语义**：业务终态看 `Snapshot.Turns[last].Status`；`Run` 的 error 只表示传输/ctx/落库失败（incomplete 不是 error）。

**测试**（`agentturn_test.go`）：

- 文本 + History + delta：历史参与 LLM 上下文但不重复提交、assistant 镜像一次、delta 顺序、terminal=complete；
- 同步工具循环：一次 Dispatch、assistant(tool_calls)+tool 回执+final、镜像两条 assistant；
- 异步 Pending：Run 阻塞 → `tool_call_waiting` → `SubmitToolResult` → complete，回执落在 tool 消息；
- 截断：`finish=length` → `TurnIncomplete` + partial 保留 + OnTerminal(incomplete)；
- 落库失败：`OnAssistant` 返回 error → Run 返回该错误、轮被立即停止（不挂起）。

回跑命令（2026-11-26）：

```text
cd src/lib/llm && gofmt -w server/agentturn.go server/agentturn_test.go && go vet ./server
cd src/lib/llm && go test -count=1 -race -run 'TestAgentTurn' ./server     # ok（10s）
cd src/lib/llm && go test -count=1 -timeout 600s ./server                 # 130s, ok（首次全量曾 2 例 Windows TempDir 文件占用清理抖动，单跑与重跑均 ok）
```

**仍未做**：tc.loop 接线（`runAgentLoop` + 输入泵 + 异步回执分流 + engineFinish 映射）、按 session 灰度开关（`Options.AgentRuntime`，默认关闭）、inbox 消费 ack 镜像、continue/next_turn 同轮语义。完成后跑 GUI e2e 再切默认。

### P3.2 tc.loop 灰度接线（2026-11-26；P4.1 已收口——灰度开关与旧路径已删除，本节保留为接入期历史记录）

**开关**（`Options`）

```go
AgentRuntime         string   // ""/"off" 默认 = 旧 chat.Engine；"pilot" = 仅 AgentRuntimeSessions；"on" = 全部
AgentRuntimeSessions []string
```

`tc.loop()` 在进入前判定（旧路径的 defer 清理/Close 对两条路径共用）：命中 → `runAgentLoop()`，否则原 `runEngineLoop()`。默认 off，全量既有测试逐字节走旧引擎。

**runAgentLoop（`agent_loop.go`）**

- 上下文：`buildAssembly()` 在首条输入落库**前**组装 → `agentHistoryFromAssembly`（SystemPrompt 转 system 消息 + 历史消息/工具调用）。
- 执行：`agentTurn`（Chat+History+internal/run+agentexec）；Step = `tc.engineLLMClient()`（与旧引擎同一份 provider/图像/usage 配置）；Tools = `agentRuntimeChatInvoker` → `dispatchToolCall`（策略/任务树/落库/通知同源）。
- 输入泵 `agentPump`：`tc.in` → 用户文本 `Insert(id,content)` / 工具回执 `SubmitToolResult`；`inboxCh` → `Insert`（inbox 意向）；`asyncDone` → 既有 `handleAsyncDone`（回执通过 `pushRuntimeToolResult` 分流到 Chat）。
- 异步回执分流：`handleAsyncDone` / `finishBackgroundTool` 统一走 `tc.pushRuntimeToolResult`（新运行时 → Chat；旧引擎 → engineInbox）。
- 落库/UI：`OnAssistant` → `persistMessage`（assistant/tool_calls 行）；`OnDelta` 正文 → `llm-receive{type:text}`（reasoning 已由 engineStepLLM 上屏，避免重复）；`EventMessage(user)` → 服务器 inbox consumed 镜像；retry 事件 → `llm-retry`。
- 终态：`finishAgentTurn` 复用 `engineFinish`/`DecideTerminal`——complete→stop、incomplete→length（含 LLM_INCOMPLETE 提示）、error→LLM_REQUEST_FAILED（max steps 映射 TOOL_LOOP_LIMIT）、interrupted→finish（ctx 取消交给取消路径）。

**测试**（`agent_loop_test.go`，mq 驱动）

- `TestAgentRuntimePilotTextTurn`：pilot 命中 session → 旧引擎调用数为 0；落库 user+assistant、`llm-receive` 文本、complete/stop。
- `TestAgentRuntimePilotLengthIncomplete`：关闭 autoContinue → incomplete/length + 半截正文 + `LLM_INCOMPLETE` 中断提示。
- `TestAgentRuntimePilotSyncTool`：同步工具一行 completed、结果回喂、complete。
- `TestAgentRuntimePilotAsyncTool`：异步 pending → 回执（`pushRuntimeToolResult`）→ 续轮 complete。
- `TestAgentRuntimePilotAsk`：ask 占位/reply 路径 → tool 行 completed、任务树 done、答复作为后续用户消息落库。
- 全量 `go test ./server`（默认 off）130s ok。

**插话独立帧（已完成 2026-11-26）**

旧引擎在 Pending 等待期收到插话会立即起一次“插入帧” LLM 请求（回答插话）并即时落库；新执行器已对齐回答语义：

- `internal/run`：await 循环内 `consumeInsert` 后立即 `runInsertStep`（Step 请求含插话后的上下文），assistant 回答 append 到 `out`，顺序为 **assistant(tool_call) → user 插话 → assistant 插话回答 → tool 回执 → 下一步**；插入帧若再产生 tool calls，不派发（合成 `insert_frame_tools_unsupported` 失败回执），`FinishError` 按 `errFinishError` 上抛。
- 同 ID 重复插话：仍回 ack（durable 重放语义），但 `consumeInsert` 返回 false，不重复起插入帧。
- 宿主侧：插话与插入帧回答经 `TurnUpdateMessage` 逐帧提交（见“轮内即时消息”），UI/落库即时可见；`finalAssistantText` 跳过最后一条 tool 消息之前的 assistant，避免把插入帧回答当作终态文本。
- 主仓 `TestAgentRuntimePilotInsert` 断言：插话分类为 insert → `llm-receive` 出现“插话回答” → 插话与回答均落库 → 终态文本仍为主帧“完成”；`internal/run` 的 `TestInsertDuringPending`（5 条消息/3 次 Step）与 `TestRunnerFactoryInsertDuringPending`（note < insert answer < tool < final）同步更新。

回跑命令（2026-11-26，全绿）：

```text
cd agent/src && go test -count=1 -race -timeout 600s ./...                       # ok 6.0s
cd src/lib/llm && go test -count=1 -run 'TestAgentRuntimePilot' ./server          # ok
cd src/lib/llm && go test -count=1 -timeout 600s ./server                         # ok 134s
```

**continue / kick（已完成 2026-11-26）**

- **continue**：`llm-start{continue:true}` 复用同轮；`FeedContinue` 的首条输入（Kind=continue）在新运行时作为普通首输入注入，`buildAssembly` 在首输入落库前组装 → LLM 上下文不重复。`TestAgentRuntimePilotContinue` 断言同一 turn 复用、user kinds `[text, continue]`、末次请求中 first question / 上一回复 / “继续”各出现 1 次。
- **kick**（subchat 首轮，无新输入）：`agentWaitFirstInput` 等待 `tc.kick`；命中后 `kickInputFromHistory` 从已组装 History 摘出末条 user（交接内容）作为 `Chat.Send` 输入、其余作为 History —— 消息已落库，**不重复持久化**；末条非 user/空 → error 终态。`TestAgentRuntimePilotKick` 经生产 `subchat_open` 路径断言交接 user 只落一条且产出 assistant。
- 首输入等待期间到达的插话/异步回执先缓存，轮建立后按到达顺序补投（与旧引擎 engineInbox 时序对齐）。

**Reasoning / Meta（已完成 2026-11-26）**

- `agent.Message` 新增 `Reasoning string` / `Meta map[string]any`；`internal/run` 把 `StepReply.Reasoning` 写入 assistant 消息（不进入正文，与旧引擎一致），并随下一步 Step 上下文回传；`stCopyMessage` 复制 Meta。
- 主仓 `agentexec`/`agent_loop` 双向映射 Reasoning/Meta（History 注入、assistant 落库镜像、Step 请求）；`TestAgentTurnKeepsReasoningAndHistoryMeta` 断言 assistant 镜像/快照含 cot、History Reasoning/Meta 进入 Step 请求；`TestRunSingleStep` 强化为 assistant.Reasoning=internal-cot。

**报文级重试配置（已完成 2026-11-26）**

- `agentTurnConfig.RetryCount/RetryBudget` → `newAgentStepFuncWithRetry` → `chat.StepOptions{MaxRetries,RetryBudget}`（与旧引擎 `RuntimeConfig` 同源）；`TestAgentStepFuncPassesRetryConfig` 断言透传。

**轮内即时消息（已完成 2026-11-26）**

旧引擎逐帧提交（assistant/tool/插话即时可见、inbox 插入帧即时 consumed）；新内核此前在轮末统一提交，存在可见时点差异。现已对齐：

- `agent.TurnUpdateMessage`：`internal/run` 的 `turnBuffer.append` 为每条新消息分配轮内 ID（`msg_N`；插话保留宿主 inbox ID）并**同步**上报 `TurnUpdate{Kind:message, Message}`；覆盖 assistant（含 tool_calls）、tool 回执、插话、插入帧回答、续写提示。
- `Chat.handleTurnUpdate` 收到即 `appendMessage` + `EventMessage`（`message_committed`），并记录 `earlyMsgs[ID]`；`handleTurnDone` 对 `TurnResult.Messages` 按同 ID 跳过，避免重复提交。
- 效果：assistant tool_call 行先于插话提交（快照顺序不变）、插话/回答立即可见；宿主 `EventMessage(user)` 即时落库并把 inbox 置 consumed，`OnAssistant` 即时镜像。
- 只提前提交插话的方案已验证会打乱顺序并产生同文重复，已回退；全量帧即时提交后 conformance 回放（P5-G22）仍全绿。
- 测试：`internal/run` 的 update 断言区分控制面（`withoutMessages`）与消息面（`messagesOf`，并核对 3 条消息角色/文本）；`agent/src` 全量 `-race`、主仓全量 `./server` 均 ok。

**异步等待占位 tool 消息（2026-11-26）**

旧引擎在异步工具等待期插入占位 tool 消息（`RuntimeConfig.PendingPlaceholder`），保证等待期间的插入帧上下文仍是 `assistant.tool_calls → tool → user`（协议合法）。新执行器已对齐：

- `internal/run.Config.PendingPlaceholder`（经 `runpub.InternalRunnerConfig` 透传）：Pending 时在上下文追加占位 tool 消息，回执到达后**就地替换**（`turnBuffer.replaceTool`），最终结果只含一条 tool 消息；`TestInsertFrameSeesPendingToolPlaceholder` 断言插入帧请求含占位、续轮请求含最终回执且无重复。
- 主仓 `agentTurnConfig.PendingPlaceholder` = `enginePendingPlaceholder`；`runAgentLoop` 在组装前调用 `engineSynthesizeDanglingToolResults()`，恢复/断链轮与旧引擎同源。

**可见重试多尝试上报（2026-11-26）**

E2E `S-LLM-RETRY-01` 暴露：UI 只收到 1 条 `llm-retry`，看不到 2/N。根因有两层：
1. 适配器把 `chat.StepOptions.OnRetry` 只累积到最后一次，Step 结束后才随 `StepReply.Retry` 上报 → Chat 只看到最后一次尝试；
2. `Chat.applyRetryUpdate` 对“相位相同”的第二次 scheduled 提前返回。

修复：
- `runpub.StepRequest.OnRetry`（新增）：适配器在 `OnRetry` 回调内**即时**调用（带 attempt/max/NextAt），runner 立即转 `TurnUpdate{Retry}` → Chat 逐次发 `retry_scheduled`（`StepReply.Retry` 仍保留最后一次，供收口/去重）。
- `applyRetryUpdate`：相位相同但 attempt 变化时仍发 `retry_scheduled/retry_started`，不重复产生 `state_changed`。
- 终态分类：`agentTurnConfig.OnStepError` 保留 Step 的原始错误（`*LLMError`），`finishAgentTurn` 在 TurnError 且 `Run` 无错误时用它走 `DecideTerminal`（retryable/code 与旧引擎同源），并用 live retry 事件维护 `tc.retryAttempt`（耗尽终态 retry_attempt=N）。
- 测试：`TestRetryLifecycleMultiScheduled`（两条 scheduled + succeeded、终态 attempt=2）、`TestAgentStepFuncReportsRetriesLive`（适配器在 Step 结束前回调两次，attempt/max/NextAt 形状正确）。
- `RetryState.Wait`（新增，additive）：策略等待值随 scheduled 帧带出；主仓 `agent_loop` 的 `retry_wait_ms` 优先取 `Wait`，避免由 `NextAt` 反算时被派发调度抖动扣掉 1~N ms（`Retry-After: 2` 稳定为 2000；`TestTurnVisibleRetryEvents` 连跑 5 次绿，此前偶发 1999）。

**GUI e2e（2026-11-26，新运行时 `CHONKPILOT_AGENT_RUNTIME=on`）**

首轮全量（116 点）**114 PASS / 1 FAIL / 1 SKIP**，唯一 FAIL = `S-LLM-RETRY-01`（已修复并单点复跑 PASS）。修复后全量复跑（生产默认新运行时、无环境变量）：**115 PASS / 0 FAIL / 1 SKIP**；SKIP = `S-DOCS-01`（转换器 `dist/mcps/markitdown/markitdown-mcp.exe` 未构建，与旧套件同口径）。日志 `/e/TEMP/e2e-runtime2.log`，报告 `src/test/chonkpilot-gui/systest/e2e_reports/20261126-053926/report.md`。

**环境变量灰度入口（2026-11-26）**

`Options.AgentRuntime` 为空时读取 `CHONKPILOT_AGENT_RUNTIME`（`on|all|true|pilot|off`）与 `CHONKPILOT_AGENT_RUNTIME_SESSIONS`（逗号分隔）。`TestAgentRuntimeEnvMode` 覆盖 pilot/on/off 三态。

### P4.1 旧执行编排删除（2026-11-26 完成）

- 删除 `runEngineLoop` / `engineFirstInput` / `enginePump` / `engineRouteInput` / `engineRouteInsert` / `engineRuntimeConfig`、`engineTurnContext/Store/Sink/Answer/Tools`、`chatInbox`（engine_inbox.go）与 `Server.engine` 单例；`tc.loop` 唯一执行路径 = `runAgentLoop`（agentTurn 桥 → Chat + internal/run）。
- 灰度开关（`Options.AgentRuntime/AgentRuntimeSessions` 与环境变量）删除；生产与测试同一路径，无需 pilot 配置。
- 保留并继续服务新运行时：`engineLLMClient/engineStepLLM`（压缩/思维链/usage/超窗）、`engineFinish`（DecideTerminal）、`engineSynthesizeDanglingToolResults`；宿主侧会话队列（inbox/next_turn）、tool-retry、通知队列、群聊调度仍是驱动 Chat 的适配器，**不是**旧执行编排，未删除。
- 测试迁移：行为用例全部改跑新路径（含恢复/断链/插话/群聊/重试）；仅删除“已删除端口”的专测（`chatInbox` FIFO、`engineTurnStore.SavePendingTool`）并保留其行为覆盖（dispatch 预落 running、chat 占位）；`engineTurnCalls` 保留为测试钩子（恒 0，断言“不再走旧引擎”）。主仓全量 `./server` 绿（132s）。
- GUI e2e（P4.1 后）：首轮 114 PASS/1 FAIL/1 SKIP，FAIL=`S-ASK-01`（`turn-start` 先于消息落库广播 → 测试立刻读历史存在时序抖动；断言改为 10s 内有界轮询，语义不变）。第二轮 114 PASS/1 FAIL/1 SKIP，FAIL=`R-THEME-01` 仅“主题还原 light”超时（前两项 usr/DOM dark 均过；单独跑 restart 点因缺少 seeded 前置不可比，属 GUI 偶发）。第三轮全量 **115 PASS / 0 FAIL / 1 SKIP**（SKIP=`S-DOCS-01`：转换器未构建），日志 `/e/TEMP/e2e-p41c.log`，报告 `e2e_reports/20261126-071114/report.md`。
- 结论：P4.1 的删除不改变外部行为；唯一改动是测试读取时序的稳健化。

**生产切换（2026-11-26）**：桌面单体入口 `src/lib/appwire` 在 `Options.AgentRuntime` 上默认填 `"on"`（未设置环境变量时），即**生产默认新运行时**；设置 `CHONKPILOT_AGENT_RUNTIME=off` 可回退旧引擎（进程重启生效）。`llm/server` 库级 `Options` 默认仍为 off，保留旧引擎单测/影子基线可运行（不删除既有断言）。

**剩余缺口**

- 无已知阻断项。生产默认已切到新运行时（P4.1 旧编排已删除）；GUI e2e 全量（新运行时，无环境变量）115 PASS / 0 FAIL / 1 SKIP。
- 工具回执 `Meta` 已闭环（2026-11-26）：`run.ToolOutcome.Meta` → tool 消息 `Meta`（同步）与 `TurnInputToolResult.Result.Meta`（异步）；主仓 `agentToolExecutor` 从 `chat.ToolResult.Meta` 透传。测试：`TestToolLoopSyncCarriesResultMeta`、`TestAgentToolExecutorMapsOutcomes`（含 meta 断言）。

### 仍在 P3.1 之后

- P3.2 已完成：流式通道 P3-G24、Step/Tool 适配器、agentTurn 桥、tc.loop 接线、插入帧、生产默认 on（appwire）、parity 缺口清零、GUI e2e 全绿。
- P4.1 已完成（旧编排删除，单一执行路径）；P4.2 已完成（2026-11-26 删除 Engine/chatadapter/parity/agentshadow，`chat` 仅留数据/端口契约）；P4.3 导出白名单/依赖守卫（agent 侧已完成，见 P4-G23；主仓导出面随 P4.2 删除收口）。
- P5.1 GroupPolicy 纯决策化（已完成，见 P5-G21）；P5.2 Ask/WaitTurn/RunOnce（已完成，见 P5-G12）；P5.3 waiting/late_result 收口（已完成，见 P5-G20）；P5.4 最终 conformance（已完成，见 P5-G22）。

### 主仓接入现状

- `agentstore`（bbolt）已落地并通过契约/恢复/prune/migration/artifact 测试。
- `llm/server` 有默认关闭的 `Options.AgentBridge` 回退调用点（task_done/ask），旧路径优先、fail-open。
- `agentshadow_test.go` 已在主仓内跑旧 engine vs 新 Chat（单步/工具/错误/pending+insert/bbolt 重启恢复）。
- 生产 turn 默认执行器切换仍待 P3.1 收尾（当前仅提供可选 `RunnerFactory` + `agent/runpub.NewInternalRunner`）；当前不要打开 AgentBridge 作为主执行路径。

### 验收进度快照（2026-11-26，P4.2 删除后；最终代码全量）

- 已完成/绿：`build-desktop.ps1 -Debug`（P4.2 删除后重建）；agent/src、chat/src 全量 `-race`（chatadapter/hostbridge/parity 已删除）；主仓 `llm/server` 全量（普通/`-tags split` 均绿，177s/368s，负载较高）；前端 `npm test` **918 PASS / 0 FAIL**；GUI e2e 全量（P4.2 后最终产物）**115 PASS / 0 FAIL / 1 SKIP**，报告 `e2e_reports/20261126-104834/report.md`，日志 `/e/TEMP/e2e-p42b.log`（SKIP = S-DOCS-01 转换器产物缺失；首轮全量 `S-EXPLORE-01` 因 20s 树展开等待超时 FAIL，单点复跑 PASS，全量重跑绿）。
- L1：`src/lib/{appwire,assembly,data,filesys,gui,gwadapter,llm,mcp-server,task,workspace}` 全绿；`src/desktop`（无测试）/`src/others`/`src/tools/genmsg` 绿；data/llm `-tags split` 绿（`llm/server` split 首次批量跑出现一次未复现失败，独立连跑 3 次均绿；顺带修复：framework `heartbeat_split.go` 未用 import、主仓 `sweep_split_test.go` 的 `Errors()`/事件发布口径、`src/lib/gui/go.mod` tidy（临时 hostbridge 依赖后已移除））。
- L2：全模块绿（`data/filesys/gui/lib/llm/mcp-gateway/mcp-server/plugin-history/plugin-memory/plugin`）。修复：`lib/mq`、`data/persist`、`plugin/instance` 的 `bus.Emit → Publish`；`llm` tidy（P4.2 移除 chatadapter；hostbridge 已删除），并把 `startLLM` 临时根目录收尾改为 Stop → data.Reset → 有界重试删除（消除异步续轮 goroutine 持 prjusr 库句柄导致的 Windows TempDir 清理偶发失败）；`filesys` 请求改「高位订阅观察派发 Value」保留 mapErr 错误码断言；`mcp-gateway` 方法面改 `buscall`，已移除方法面以「无应答超时」断言。
- L3：`run_mcp_server_tests.py` 适配 D-71（内核 `capability/tools` 已迁至插件 → `--tools-dir` 改为可选，缺目录 = 无内核工具契约、不再硬失败）：15 PASS / 0 FAIL / 8 SKIP（SKIP = file/web/task 已迁插件 + service 需管理员）。P4.2 后另需先跑 `build-mcp-server.ps1` 产出 `dist/other/chonkpilot-mcp-server.exe`（`build-desktop.ps1` 会清理 `dist/other`，不产出该 exe）。
- sibling 仓全量：framework（host/plugin）、util、plugins（browser/desktop/file/history/mcp/memory/remote/session/task/todo/crontab/codegraph+treesitter+vfts）、webview2 全绿；`sdk/enginehost` 首轮与多任务并发时命中 600s 超时（单独复跑 2.2s 绿，属负载抖动）；codegraph/vfts 需按仓库 README 设置 CGO（`third_party/zvec/include` + `.lib`/`.dll`），缺该环境时的 build failed 属环境前置、非代码失败。
- 文档守卫修复：P4.2 删除 `chat/src/turnstate.go` 后，`docs/spec/60-reference/64-配置项一览.md` 的 `turnEventLog` 行改为「历史键（无消费者）+ `src/lib/data/internal/config/validate.go` 校验」，前端 `docConfigRefs` 守卫复跑 **918 PASS / 0 FAIL**。
- P4.2：**已完成（2026-11-26 用户批准立即删除）**。删除 `chat/src/{engine,turnstate,lifecycle}.go`、引擎测试、`chatadapter`/`parity` 整包、主仓 `agentshadow_*` 与引擎专用端口；`chat` 仅保留数据/端口契约（`contract.go`/`types.go`/`ports.go`），`chatest` 仅留 LLM/Tools/Catalog fake。删除后已复跑：agent `-race`（agent/src、chat）、主仓 `llm/server` plain/split、L2 llm、build、全量 e2e（见上）。行为覆盖由 agent 状态/conformance/store 测试 + e2e 承担。

## 最终验收门禁（所有实现完成后执行，未通过不得收口）

实现任务（P3.1/P3.2/P4/P5）全部完成且单元/集成测试全绿后，按以下顺序跑全量；任何 FAIL 先修复并重跑，真实阻塞才停下报告：

1. **构建**：主仓 `build-desktop.ps1 -Debug`（GUI e2e 必需；记录构建日志与产物路径）。
2. **agent 侧**：`agent/src`、`chat/src` 全部 `go vet` + `go test -count=1 -race`。
3. **主仓 L1**：`src/lib` 各模块、`src/desktop`、`src/others`、`src/tools/genmsg` 的 `go test -count=1`；`data`/`llm`/`framework plugin` 的 `-tags split` 补跑。
4. **主仓 L2**：`src/test/*/unittest` 全模块。
5. **前端**：`src/frontend` `npm test`。
6. **L3**：MCP server 契约脚本。
7. **L4 GUI e2e**：`src/test/chonkpilot-gui/systest/run_all.py` **全量**（不要 `--fast`/`--group`）；记录 PASS/SKIP/FAIL 计数、失败套件名与首条失败行、日志路径。e2e 超过一次运行窗口时保存进度，下次从断点继续，不因超时判失败。
8. **主仓集成**：`agentstore`、`agentshadow`、`AgentBridge` 测试；sibling 仓（framework/util/plugins/agent/webview2）按全量口径回跑。

通过标准：上述所有命令全绿（e2e 允许明确记录的 SKIP，不允许未归因 FAIL），并产出汇总：分层结果表 + e2e 三态计数 + 日志位置 + 构建产物路径。只有此时才暂停每小时自动化。
