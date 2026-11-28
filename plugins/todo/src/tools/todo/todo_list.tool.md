# 基本信息
```yaml
name: todo_list
title: 列出待办
args: todo_list --input={RAW-INPUT-FILE}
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
只读列出当前项目-用户（prjusr）的待办。可按完成状态过滤（`all` / `active` / `done`），并按文本搜索（`query`，不区分大小写）。

返回项按「未完成在前、已完成在后；组内按创建时间升序」排序。`items` 是按过滤条件命中的条目，`count` 为命中数；`total` / `active` / `done` 始终是**全量**计数。需要新增 / 修改 / 删除时用 `todo_add` / `todo_update` / `todo_delete`。

# 参数
```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "filter": {
      "type": "string",
      "enum": ["all", "active", "done"],
      "description": "完成状态过滤：all = 全部（缺省），active = 未完成，done = 已完成"
    },
    "query": {
      "type": "string",
      "description": "可选：文本搜索（不区分大小写，包含匹配）"
    }
  }
}
```

# 返回值
```json
{
  "ok": true,
  "count": 2,
  "total": 3,
  "active": 2,
  "done": 1,
  "filter": "active",
  "query": "",
  "items": [
    { "id": "8f14e45f-ceea-467a-9b2f-0f0e5a1b2c3d", "text": "写迁移说明",
      "done": false, "createdAt": 1763900000000, "updatedAt": 1763900000000 }
  ]
}
```

参数非法（如 `filter:"pending"`）为 `isError=true` + `{"ok":false,"error":"invalid_filter: …"}`。