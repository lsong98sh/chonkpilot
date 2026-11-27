# 基本信息
```yaml
name: todo_update
title: 更新待办
args: todo_update --input={RAW-INPUT-FILE}
async: sync
category: todo
hot: true
runtime: plugin
idempotent: true
output: json
timeout: 30
touch_files: false
```

# 摘要
按 `id` 更新一条待办的文本与 / 或完成状态（`text` / `done` 至少提供一项，可同时提供）。`text` 会 trim，必须非空且不超过 2000 个字符；`done` 显式 `true/false` 用于标记完成 / 取消完成。更新成功后 `updatedAt` = 当前时间毫秒。

返回更新后的条目（`item`）与全量计数；`changed=true`。`id` 不存在 → 失败 `not_found`。

# 参数
```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "id": {
      "type": "string",
      "description": "待办 id（必需；从 todo_list 返回的 items[].id 取）"
    },
    "text": {
      "type": "string",
      "description": "可选：新文本（trim 后非空，≤ 2000 字符）"
    },
    "done": {
      "type": "boolean",
      "description": "可选：完成状态（true = 已完成，false = 未完成）"
    }
  },
  "required": ["id"]
}
```

# 返回值
```json
{
  "ok": true,
  "changed": true,
  "total": 3,
  "active": 1,
  "done": 2,
  "item": { "id": "8f14e45f-ceea-467a-9b2f-0f0e5a1b2c3d", "text": "写迁移说明",
            "done": true, "createdAt": 1763900000000, "updatedAt": 1763901300000 }
}
```

失败为 `isError=true` + `{"ok":false,"error":"…"}`；错误码前缀：`invalid_args`（缺 id / 两项都未提供）、
`not_found`（id 不存在）、`empty`、`too_long`、`too_large`、`missing_instance`。