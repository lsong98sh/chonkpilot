/**
 * MCP 配置表单的 AI 填写 descriptor（AIFORM-1）。
 *
 * 只开放“连接方式/启动参数/端点”等基础字段；level/enabled/isolate/沙箱/hot_tools
 * 属于归属与安全语义，env/headers 可能含密钥，均不进入 AI 上下文。
 */
export function createMcpDescriptor(t = (key) => key) {
  return {
    key: 'config.mcp',
    title: t('config.mcp.aiFillDialogTitle') || 'MCP 配置',
    fields: [
      {
        key: 'name',
        label: t('config.mcp.name'),
        type: 'string',
        required: true,
        help: 'server 名称，^[A-Za-z][A-Za-z0-9_]*$',
      },
      {
        key: 'transport',
        label: t('config.mcp.transport'),
        type: 'enum',
        required: true,
        options: ['stdio', 'http', 'sse'],
        help: 'stdio = 本机进程；http/sse = 远程端点；auto 由用户决定',
      },
      {
        key: 'description',
        label: t('config.mcp.description'),
        type: 'string',
        help: '一句话说明该 MCP 提供什么能力',
      },
      {
        key: 'url',
        label: t('config.mcp.serverUrl'),
        type: 'string',
        help: 'transport 为 http/sse 时的端点',
      },
      {
        key: 'runtime',
        label: t('config.mcp.runtime'),
        type: 'string',
        help: 'stdio 时的可执行文件，例如 npx / uvx / node',
      },
      {
        key: 'args',
        label: t('config.mcp.args'),
        type: 'array',
        schema: { type: 'array', items: { type: 'string' } },
        help: 'stdio 时的启动参数，逐个字符串（不做 shell 解析）',
      },
      {
        key: 'namespace',
        label: t('config.mcp.namespace'),
        type: 'string',
        help: '工具名前缀；不确定可留空',
      },
      {
        key: 'timeout',
        label: t('config.mcp.timeout'),
        type: 'integer',
        help: '请求超时（秒）；不确定可留空',
      },
    ],
    rules: [
      {
        when: { transport: ['http', 'sse'] },
        then: { show: ['url'], required: ['url'], hide: ['runtime', 'args'] },
      },
      {
        when: { transport: 'stdio' },
        then: { show: ['runtime', 'args'], required: ['runtime'], hide: ['url'] },
      },
    ],
    ai: {
      enabled: true,
      sensitive: ['env', 'headers', 'level', 'enabled', 'isolate', 'cwd', 'hot_tools'],
      immutableOnEdit: ['name'],
    },
    context: {
      notes: [
        'env / headers 可能含密钥，不会送到模型，也不会被代填。',
        'level（归属）、enabled / isolate / sandbox、hot_tools 不代填，由用户决定。',
        'MCP 草稿保存并连接后，才能加载工具。',
      ],
    },
  }
}