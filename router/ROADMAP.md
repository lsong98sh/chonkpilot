# chonkpilot-router 演进规划（索引）

> 完整方案已迁至 [docs/design.md](file:///e:/BizWorks/chonkpilot-router/docs/design.md)。
> 本文只保留入口与已定稿决定，避免双份文档分叉。

## 已定稿（2026-10-22）

1. **路由状态**：允许但默认关闭 —— `Health`/`Sticky` 为 nil 时纯无状态，显式注入时只存有界路由统计。
2. **auto 触发**：`Request.Route`（`Provider != ""` 永远走显式路径，不使用 `"auto"` 保留名）。
3. **`Message.Kind`**：方案 A —— 新增 `Synthetic` + echo 兼容回退 + OpenAI 请求体删除 `kind`，三步迁移。

## 待定

4. `Spec` 元数据来源：usr `llms` 新字段，还是内置 model catalog。
5. 是否继续坚守纯标准库（决定语义路由只能外置）。
6. 预算/成本做到哪一层（仅闸门 vs 聚合统计）。

## 文档导览

| 内容 | 位置 |
|---|---|
| 测试文件命名约定与现状映射 | [design.md §1](file:///e:/BizWorks/chonkpilot-router/docs/design.md) |
| 消费侧冻结清单 / 行为契约 | design.md §2 |
| 对外/对内分层目标 | design.md §3 |
| 数据与接口设计 | design.md §4 |
| **改造步骤（含每步消费方影响）** | design.md §5 |
| 消费方必须改动汇总 | design.md §5 末节 |
| 回归门禁与发布 | design.md §6 |
| 开源对照与取舍 | design.md §7 |
