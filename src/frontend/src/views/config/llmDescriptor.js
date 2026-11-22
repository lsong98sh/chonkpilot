/**
 * LLM 配置表单的 AI 填写 descriptor（AIFORM-1）。
 *
 * 只描述 AI 可理解/可填的字段；表单本身仍是手写 Vue。
 * 不包含 apiKey / headers / extraParams（敏感或结构化，交给用户）。
 */
export function createLlmDescriptor(t = (key) => key) {
  return {
    key: 'config.llm',
    title: t('config.llm.aiFillDialogTitle') || 'LLM 配置',
    fields: [
      {
        key: 'name',
        label: t('config.llm.name'),
        type: 'string',
        required: true,
        help: 'provider 展示名，例如“智谱 GLM”',
      },
      {
        key: 'protocol',
        label: t('config.llm.protocol'),
        type: 'enum',
        required: true,
        options: ['openai', 'responses', 'anthropic'],
        help: 'openai = Chat Completions；responses = Responses API；anthropic = Anthropic Messages',
      },
      {
        key: 'baseUrl',
        label: t('config.llm.baseUrl'),
        type: 'string',
        required: true,
        help: 'API 端点，例如 https://open.bigmodel.cn/api/paas/v4',
      },
      {
        key: 'model',
        label: t('config.llm.model'),
        type: 'string',
        required: true,
        help: '模型 id，例如 glm-4.6 / gpt-4o',
      },
      {
        key: 'maxContextToken',
        label: t('config.llm.maxContextToken'),
        type: 'integer',
        required: true,
        help: '上下文窗口 token 数；不确定时按模型公开规格填，用户可改',
      },
      {
        key: 'maxOutputToken',
        label: t('config.llm.maxOutputToken'),
        type: 'integer',
        help: '最大输出 token；不确定可留空',
      },
      {
        key: 'maxToolIterations',
        label: t('config.llm.maxToolIterations'),
        type: 'integer',
        help: '最大工具迭代轮数；不确定可留空',
      },
      {
        key: 'capability.reasoning',
        label: t('config.llm.capabilityReasoning'),
        type: 'integer',
        help: '推理能力档位：0=不具备，1~5 依次增强',
      },
      {
        key: 'capability.vision',
        label: t('config.llm.capabilityVision'),
        type: 'integer',
        help: '识图能力档位：0=不具备，1~5 依次增强',
      },
      {
        key: 'reasoningEffort',
        label: t('config.llm.thinking'),
        type: 'enum',
        options: ['low', 'high', 'max'],
        help: '思考档位；留空 = 不显式开启',
      },
      {
        key: 'temperature',
        label: t('config.llm.temperature'),
        type: 'number',
        help: '0~2；不确定时用 0.7 左右',
      },
    ],
    rules: [],
    ai: {
      enabled: true,
      sensitive: ['apiKey', 'headers', 'extraParams'],
      immutableOnEdit: [],
    },
    context: {
      notes: [
        'apiKey / headers / extraParams 不会送到模型，也不会被代填。',
        'baseUrl、上下文窗口等模型规格可能过时；请提示用户用「测试连接」验证后再保存。',
      ],
    },
  }
}