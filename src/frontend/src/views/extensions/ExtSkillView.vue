<template>
  <!-- 扩展内容视图（skill）：布局 extension-layout 的一个固定页签；实现见 ExtensionAssetView。 -->
  <ExtensionAssetView asset-kind="skill" label-key="fileTree.ext_tab_skill" />
</template>

<script setup>
import ExtensionAssetView from './ExtensionAssetView.vue'

defineOptions({ name: 'ExtSkillView' })
</script>
