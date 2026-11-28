# 基本信息
```yaml
name: todo_delete
title: 删除待办
args: todo_delete --input={RAW-INPUT-FILE}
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
按 `id` 删除一条待办。删除成功返回被删条目（`item`）与全量计数；`deleted=1`、`changed=true`。
`id` 不存在 → 失败 `not_found`（重复删除不会静默成功，便于调用方区分「删了」与「本来就没有」）。

# 参数
```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "id": {
      "type": "string",
      "description": "待办 id（必需；从 todo_list 返回的 items[].id 取）"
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
  "deleted": 1,
  "total": 2,
  "active": 1,
  "done": 1,
  "item": { "id": "8f14e45f-ceea-467a-9b2f-0f0e5a1b2c3d", "text": "写迁移说明",
            "done": false, "createdAt": 1763900000000, "updatedAt": 1763900000000 }
}
```

失败为 `isError=true` + `{"ok":false,"error":"…"}`；错误码前缀：`invalid_args`（缺 id）、`not_found`、
`too_large`（写入后整份列表超上限）、`missing_instance`。