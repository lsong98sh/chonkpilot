# 基本信息
```yaml
name: todo_add
title: 新增待办
args: todo_add --input={RAW-INPUT-FILE}
async: sync
category: todo
hot: true
runtime: plugin
idempotent: false
output: json
timeout: 30
touch_files: false
```

# 摘要
在当前项目-用户的待办里新增一条（`done=false`，创建 / 更新时间 = 当前时间毫秒）。文本会 trim，必须非空且不超过 2000 个字符。

返回新条目（`item`）与更新后的全量计数；`changed=true`。需要看全部条目请调用 `todo_list`。

# 参数
```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "text": {
      "type": "string",
      "description": "待办内容（必需；trim 后非空，≤ 2000 字符）"
    }
  },
  "required": ["text"]
}
```

# 返回值
```json
{
  "ok": true,
  "changed": true,
  "total": 4,
  "active": 3,
  "done": 1,
  "item": { "id": "0c1f2a9e-3b4d-4c5e-8f6a-7b8c9d0e1f2a", "text": "修复构建脚本",
            "done": false, "createdAt": 1763901234567, "updatedAt": 1763901234567 }
}
```

失败为 `isError=true` + `{"ok":false,"error":"…"}`；错误码前缀：`empty`（空文本）、`too_long`（超长）、
`too_large`（写入后整份列表超过存储上限 32768 字符）、`missing_instance`（无项目实例上下文）。