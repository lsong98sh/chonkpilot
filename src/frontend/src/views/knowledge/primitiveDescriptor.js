/**
 * 工具/技能/资源等“原语”编辑页的 AI 填写 descriptor（AIFORM-1）。
 *
 * 只开放 title / description / content；parameters（JSON Schema 文本）、meta、refs、delegate
 * 属于结构化/引用/安全语义，保留人工确认。正文的「AI 优化」仍走既有 prompt-optimise，不受影响。
 */
export function createPrimitiveDescriptor(t = (key) => key) {
  return {
    key: 'knowledge.primitive',
    title: t('knowledgeList.ai_generate_title') || '原语',
    fields: [
      {
        key: 'title',
        label: t('knowledgeList.title') || '标题',
        type: 'string',
        required: true,
        help: '契约标题，简短描述该能力',
      },
      {
        key: 'description',
        label: t('knowledgeList.description') || '描述',
        type: 'string',
        help: '一段话说明用途、边界与典型场景',
      },
      {
        key: 'content',
        label: t('knowledgeList.content') || '正文',
        type: 'string',
        help: '按该类型的大纲生成；Markdown 正文',
      },
      {
        key: 'parameters',
        label: t('knowledgeList.parameters') || '参数',
        type: 'string',
        fillable: false,
        help: 'JSON Schema 文本，保留人工确认',
      },
    ],
    rules: [],
    ai: {
      enabled: true,
      sensitive: ['meta', 'refs', 'delegate'],
      immutableOnEdit: [],
    },
    context: {
      notes: [
        'parameters / meta / refs / delegate 不代填，由用户人工确认。',
        '正文应遵循当前原语类型的大纲；“AI 优化”仍走既有提示词优化链路。',
      ],
    },
  }
}