<template>
  <div class="bar-editor">
    <!-- 左：条目列表（按区分组）+ 新建三类条目 -->
    <aside class="be-left">
      <div class="pane-head">
        <span class="ico"><LfIcon :name="bar === 'statusbar' ? 'activity' : 'wrench'" :size="13" /></span>
        <b>{{ title }}</b>
        <span class="grow" />
        <span class="lf-tag">{{ items.length }} 个条目</span>
      </div>
      <div class="pane-body">
        <template v-for="zone in zones" :key="zone.value">
          <div class="zone-title">{{ zone.label }}区<span class="zcount">{{ itemsOf(zone.value).length }}</span></div>
          <div
            v-for="item in itemsOf(zone.value)"
            :key="item.id"
            class="item-row"
            :class="{ selected: item.id === selectedId }"
            @click="selectBarItem(bar, item.id)"
          >
            <!-- 图标表示**类型**（按钮 / 菜单 / 视图），label 表示**名称**（视图条目取视图名） -->
            <span class="type" :title="kindLabel(item.kind)">
              <LfIcon :name="typeIcon(item.kind)" :size="13" />
            </span>
            <span class="lbl" :title="itemTitle(item)">{{ itemTitle(item) }}</span>
            <button
              v-if="zone.value !== 'left'"
              class="mini"
              :title="`移到${prevZoneLabel(zone.value)}`"
              @click.stop="setBarItemZone(bar, item.id, prevZone(zone.value))"
            >
              ←
            </button>
            <button
              v-if="zone.value !== 'right'"
              class="mini"
              :title="`移到${nextZoneLabel(zone.value)}`"
              @click.stop="setBarItemZone(bar, item.id, nextZone(zone.value))"
            >
              →
            </button>
            <button class="mini" title="上移" @click.stop="moveBarItem(bar, item.id, -1)">
              ↑
            </button>
            <button class="mini" title="下移" @click.stop="moveBarItem(bar, item.id, 1)">
              ↓
            </button>
            <button class="mini danger" title="删除" @click.stop="removeBarItem(bar, item.id)">
              ✕
            </button>
          </div>
          <div v-if="!itemsOf(zone.value).length" class="zone-empty">（空）</div>
        </template>
      </div>
      <div class="pane-foot">
        <button class="lf-btn" @click="addBarItem(bar, 'button', 'left')">
          <LfIcon name="square" :size="12" /> 按钮
        </button>
        <button class="lf-btn" @click="addBarItem(bar, 'menu', 'left')">
          <LfIcon name="menu" :size="12" /> 菜单
        </button>
        <button class="lf-btn" @click="addBarItem(bar, 'view', 'left')">
          <LfIcon name="layout-panel-left" :size="12" /> 视图
        </button>
        <button class="lf-btn" @click="addBarItem(bar, 'image', 'left')">
          <LfIcon name="image" :size="12" /> 图片
        </button>
        <button class="lf-btn" @click="addBarItem(bar, 'separator', 'left')">
          <LfIcon name="separator-horizontal" :size="12" /> 分割线
        </button>
      </div>
    </aside>

    <!-- 右：按条目类型只渲染对应的那一套编辑界面 -->
    <section class="be-right">
      <!-- 栏级页签：条目 / 栏（厚度 + 整条栏与每个区的背景） -->
      <div class="be-subtabs">
        <button
          v-for="t in subTabs"
          :key="t.key"
          class="be-subtab"
          :class="{ active: subTab === t.key }"
          @click="subTab = t.key"
        >
          <LfIcon :name="t.icon" :size="12" />{{ t.label }}
        </button>
      </div>

      <!-- 栏：厚度（按摆放方向取高/宽）+ 整条栏与三个区的背景 -->
      <div v-if="subTab === 'bar'" class="be-bg">
        <div class="bg-group">
          <div class="group-title">栏厚度</div>
          <div class="size-row">
            <div class="lf-field">
              <label>尺寸（上/下栏 = 高；左/右栏 = 宽）</label>
              <div class="size-input">
                <input
                  type="number"
                  min="0"
                  step="1"
                  :value="barSizeParts.num"
                  :disabled="barSizeIsContent"
                  placeholder="自动"
                  @change="patchBarSizeNum($event.target.value)"
                />
                <select :value="barSizeParts.unit" @change="patchBarSizeUnit($event.target.value)">
                  <option value="auto">auto</option>
                  <option value="fit-content">fit-content</option>
                  <option value="px">px</option>
                  <option value="em">em</option>
                  <option value="rem">rem</option>
                </select>
              </div>
            </div>
          </div>
          <p class="tip">
            auto = 跟随主题默认厚度；fit-content = 贴合内容（顶栏/状态栏按内容实测）。
          </p>
        </div>
        <div class="bg-group">
          <div class="group-title">整条栏背景</div>
          <LfColorField :model="barObject.background ?? ''" @color="patchBarBackground" />
        </div>
        <div class="bg-zones">
          <div v-for="z in zones" :key="z.value" class="bg-group">
            <div class="group-title">{{ z.label }}区背景（覆盖整条栏）</div>
            <LfColorField
              :model="barObject.zoneBackground?.[z.value] ?? ''"
              @color="(c) => patchZoneBackground(z.value, c)"
            />
          </div>
        </div>
      </div>

      <template v-else>
      <div v-if="!current" class="be-empty">
        <LfIcon name="mouse-pointer-click" :size="22" />
        <div>在左侧选择一个条目；或用底部按钮新建「按钮 / 菜单 / 视图」。</div>
      </div>
      <!-- ① 按钮 -->
      <template v-else-if="current.kind === 'button'">
        <div class="pane-head">
          <span class="ico"><LfIcon name="square" :size="13" /></span>
          <b>按钮编辑</b>
          <span class="grow" />
          <span class="kind-tag">{{ itemTitle(current) }}</span>
        </div>
        <div class="pane-body">
          <div class="form-cols">
            <div class="col">
              <div class="group-title">外观</div>
              <div class="lf-field">
                <label>文本</label>
                <input type="text" :value="current.label" @input="patch({ label: $event.target.value })" />
              </div>
              <div class="lf-field">
                <label>图标</label>
                <div class="icon-line">
                  <LfIconPicker :value="current.icon ?? ''" :name-key="`bar-${current.id}`" @pick="(n) => patch({ icon: n })" />
                  <input
                    type="text"
                    :value="current.icon ?? ''"
                    placeholder="图标名 / emoji / 图片地址"
                    @input="patch({ icon: $event.target.value })"
                  />
                  <span class="icon-preview"><LfIcon :name="current.icon ?? ''" :size="16" fallback="—" /></span>
                </div>
                <p class="tip">图标从下拉选择器里按分类挑选（IDE / 办公 / LLM / 代码 / 文件 / 工具 / 配置 / 箭头 / 媒体 / 通用）。</p>
              </div>
              <div class="lf-field">
                <label>按钮样式</label>
                <div class="seg">
                  <button
                    v-for="s in styles"
                    :key="s.key"
                    class="seg-btn"
                    :class="{ active: current.style === s.key }"
                    @click="patch({ style: s.key })"
                  >
                    {{ s.label }}
                  </button>
                </div>
              </div>
              <div class="lf-field">
                <label>提示文字（tooltip）</label>
                <input type="text" :value="current.tooltip ?? ''" @input="patch({ tooltip: $event.target.value })" />
              </div>
              <div class="lf-field inline">
                <label>
                  <input type="checkbox" :checked="current.visible !== false" @change="patch({ visible: $event.target.checked })" />
                  显示
                </label>
                <label>
                  <input type="checkbox" :checked="!!current.disabled" @change="patch({ disabled: $event.target.checked })" />
                  禁用
                </label>
              </div>
            </div>

            <div class="col">
              <div class="group-title">位置</div>
              <div class="lf-field">
                <label>所在区</label>
                <div class="seg">
                  <button
                    v-for="z in zones"
                    :key="z.value"
                    class="seg-btn"
                    :class="{ active: (current.zone ?? 'left') === z.value }"
                    @click="setBarItemZone(bar, current.id, z.value)"
                  >
                    {{ z.label }}
                  </button>
                </div>
              </div>
              <div class="group-title">命令（必填）</div>
              <LfCommandEditor
                :model="current.command ?? null"
                :slot-key="`bar:${bar}:${current.id}`"
                @change="(cmd) => patch({ command: cmd })"
              />
            </div>
          </div>
        </div>
      </template>

      <!-- ② 菜单：左右分栏（左树 / 右编辑），顶层与二级同一套 -->
      <template v-else-if="current.kind === 'menu'">
        <div class="pane-head">
          <span class="ico"><LfIcon name="menu" :size="13" /></span>
          <b>菜单编辑 · {{ itemTitle(current) }}</b>
          <span class="grow" />
          <button class="lf-btn" @click="addMenuNode(bar, current.id, null, false)">
            ＋ 条目
          </button>
          <button class="lf-btn" @click="addMenuNode(bar, current.id, null, true)">
            ＋ 子菜单
          </button>
        </div>
        <div class="menu-split">
          <!-- 左树：点选 -->
          <div class="ms-tree">
            <div class="ms-title">菜单结构</div>
            <div class="ms-body">
              <LfMenuNodeList :nodes="current.children ?? []" :bar="bar" :item-id="current.id" :depth="0" />
              <div v-if="!(current.children ?? []).length" class="lf-empty">菜单还没有条目。</div>
            </div>
          </div>
          <!-- 右编辑：所选条目的属性 + 命令 -->
          <div class="ms-edit">
            <div class="ms-title">
              条目设置{{ currentMenuNode ? ` · ${currentMenuNode.label}` : '' }}
            </div>
            <div class="ms-body">
              <div v-if="!currentMenuNode" class="lf-empty">在左侧点选一个菜单条目进行编辑。</div>
              <template v-else>
                <div class="mn-label-row">
                  <label>条目文本</label>
                  <input type="text" :value="currentMenuNode.label" @input="patchMenu({ label: $event.target.value })" />
                  <label>图标</label>
                  <LfIconPicker
                    :value="currentMenuNode.icon ?? ''"
                    :name-key="`node-${currentMenuNode.id}`"
                    @pick="(n) => patchMenu({ icon: n })"
                  />
                  <input
                    type="text"
                    class="icon-input"
                    :value="currentMenuNode.icon ?? ''"
                    @input="patchMenu({ icon: $event.target.value })"
                  />
                  <label>可见</label>
                  <input
                    type="checkbox"
                    :checked="currentMenuNode.visible !== false"
                    @change="patchMenu({ visible: $event.target.checked })"
                  />
                </div>
                <div class="mn-sub-row">
                  <label>
                    <input
                      type="checkbox"
                      :checked="!!currentMenuNode.children?.length"
                      @change="setMenuNodeSub(bar, current.id, currentMenuNode.id, !currentMenuNode.children?.length)"
                    />
                    作为子菜单（子菜单不需要命令，可继续添加下级条目）
                  </label>
                </div>
                <template v-if="currentMenuNode.children?.length">
                  <p class="tip">该条目是子菜单，命令配置在其子条目上。</p>
                </template>
                <template v-else>
                  <div class="group-title">命令（必填）</div>
                  <LfCommandEditor
                    :model="currentMenuNode.command ?? null"
                    :slot-key="`bar:${bar}:${current.id}#${currentMenuNode.id}`"
                    @change="(cmd) => patchMenu({ command: cmd })"
                  />
                </template>
              </template>
            </div>
          </div>
          <!-- 菜单本身的外观（缩进放在最右，避免打断「树 → 编辑」的视线） -->
          <div class="ms-own">
            <div class="ms-title">菜单外观</div>
            <div class="ms-body">
              <div class="lf-field">
                <label>文本</label>
                <input type="text" :value="current.label" @input="patch({ label: $event.target.value })" />
              </div>
              <div class="lf-field">
                <label>图标</label>
                <div class="icon-line">
                  <LfIconPicker :value="current.icon ?? ''" :name-key="`bar-${current.id}`" @pick="(n) => patch({ icon: n })" />
                  <input type="text" :value="current.icon ?? ''" @input="patch({ icon: $event.target.value })" />
                </div>
              </div>
              <div class="lf-field">
                <label>按钮样式</label>
                <div class="seg">
                  <button
                    v-for="s in styles"
                    :key="s.key"
                    class="seg-btn"
                    :class="{ active: current.style === s.key }"
                    @click="patch({ style: s.key })"
                  >
                    {{ s.label }}
                  </button>
                </div>
              </div>
              <div class="lf-field">
                <label>所在区</label>
                <div class="seg">
                  <button
                    v-for="z in zones"
                    :key="z.value"
                    class="seg-btn"
                    :class="{ active: (current.zone ?? 'left') === z.value }"
                    @click="setBarItemZone(bar, current.id, z.value)"
                  >
                    {{ z.label }}
                  </button>
                </div>
              </div>
              <div class="lf-field">
                <label>提示文字（tooltip）</label>
                <input type="text" :value="current.tooltip ?? ''" @input="patch({ tooltip: $event.target.value })" />
              </div>
              <div class="lf-field inline">
                <label>
                  <input type="checkbox" :checked="current.visible !== false" @change="patch({ visible: $event.target.checked })" />
                  显示
                </label>
              </div>
            </div>
          </div>
        </div>
      </template>

      <!-- ③ 视图：内嵌一个 view，必须定义宽 / 高 -->
      <template v-else-if="current.kind === 'view'">
        <div class="pane-head">
          <span class="ico"><LfIcon name="layout-panel-left" :size="13" /></span>
          <b>视图编辑</b>
          <span class="grow" />
          <span class="kind-tag">{{ itemTitle(current) }}</span>
        </div>
        <div class="pane-body">
          <div class="lf-field">
            <label>view</label>
            <select :value="current.viewKey ?? ''" @change="chooseViewKey($event.target.value)">
              <option value="">（未选择）</option>
              <optgroup label="单例 view">
                <template v-for="v in viewOptions" :key="v.key">
                  <option v-if="v.mode === 'singleton'" :value="v.key" :disabled="v.disabled">
                    {{ v.label }}{{ v.disabled ? v.takenLabel : '' }}
                  </option>
                </template>
              </optgroup>
              <optgroup label="多实例 view（需选择配套 key）">
                <template v-for="v in viewOptions" :key="`m-${v.key}`">
                  <option v-if="v.mode === 'multi'" :value="v.key">{{ v.label }}</option>
                </template>
              </optgroup>
            </select>
          </div>
          <div v-if="currentDef?.mode === 'multi'" class="lf-field">
            <label>配套变量 key</label>
            <select :value="current.instanceKey ?? ''" @change="patch({ instanceKey: $event.target.value || null })">
              <option value="">不使用 key</option>
              <option v-for="k in keyList" :key="k.key" :value="k.key">
                {{ k.label }}（{{ k.key }}）
              </option>
            </select>
          </div>
          <p v-if="currentDef" class="desc"><LfIcon :name="currentDef.icon" :size="13" /> {{ currentDef.description }}</p>

          <div class="group-title">尺寸</div>
          <div class="lf-field inline">
            <label>
              <input type="checkbox" :checked="!!current.grow" @change="patch({ grow: $event.target.checked })" />
              撑满所在区（不写死宽 / 高）
            </label>
          </div>
          <div v-if="!current.grow" class="size-row">
            <div class="lf-field">
              <label>宽度</label>
              <div class="size-input">
                <input
                  type="number"
                  min="0"
                  step="1"
                  :value="sizeParts(current.width).num"
                  :disabled="isContentUnit(sizeParts(current.width).unit)"
                  @change="patchSize('width', $event.target.value, sizeParts(current.width).unit)"
                />
                <select
                  :value="sizeParts(current.width).unit"
                  @change="patchSize('width', sizeParts(current.width).num, $event.target.value)"
                >
                  <option value="auto">auto</option>
                  <option value="fit-content">fit-content</option>
                  <option value="px">px</option>
                  <option value="em">em</option>
                  <option value="rem">rem</option>
                  <option value="%">%</option>
                </select>
              </div>
            </div>
            <div class="lf-field">
              <label>高度</label>
              <div class="size-input">
                <input
                  type="number"
                  min="0"
                  step="1"
                  :value="sizeParts(current.height).num"
                  :disabled="isContentUnit(sizeParts(current.height).unit)"
                  @change="patchSize('height', $event.target.value, sizeParts(current.height).unit)"
                />
                <select
                  :value="sizeParts(current.height).unit"
                  @change="patchSize('height', sizeParts(current.height).num, $event.target.value)"
                >
                  <option value="auto">auto</option>
                  <option value="fit-content">fit-content</option>
                  <option value="px">px</option>
                  <option value="em">em</option>
                  <option value="rem">rem</option>
                  <option value="%">%</option>
                </select>
              </div>
            </div>
          </div>
          <p class="tip">
            view 条目直接在栏里内嵌渲染（例如搜索框），不再是一个按钮。
            尺寸支持 px / em / rem / auto / fit-content / %（百分比相对所在区）。
          </p>

          <div class="group-title">位置与外观</div>
          <div class="lf-field">
            <label>所在区</label>
            <div class="seg">
              <button
                v-for="z in zones"
                :key="z.value"
                class="seg-btn"
                :class="{ active: (current.zone ?? 'left') === z.value }"
                @click="setBarItemZone(bar, current.id, z.value)"
              >
                {{ z.label }}
              </button>
            </div>
          </div>
          <div class="lf-field">
            <label>提示文字（tooltip）</label>
            <input type="text" :value="current.tooltip ?? ''" @input="patch({ tooltip: $event.target.value })" />
          </div>
          <div class="lf-field inline">
            <label>
              <input type="checkbox" :checked="current.visible !== false" @change="patch({ visible: $event.target.checked })" />
              显示
            </label>
          </div>
        </div>
      </template>

      <!-- ④ 图片（logo）：路径或 data URL -->
      <template v-else-if="current.kind === 'image'">
        <div class="pane-head">
          <span class="ico"><LfIcon name="image" :size="13" /></span>
          <b>图片编辑</b>
          <span class="grow" />
          <span class="kind-tag">{{ itemTitle(current) }}</span>
        </div>
        <div class="pane-body">
          <div class="lf-field">
            <label>图片地址（路径 / data URL）</label>
            <input
              type="text"
              :value="current.src ?? ''"
              placeholder="/chonkpilot.png 或 data:image/png;base64,..."
              @input="patch({ src: $event.target.value })"
            />
          </div>
          <div class="img-preview">
            <img v-if="current.src" :src="current.src" :alt="current.alt || ''" />
            <span v-else class="img-empty"><LfIcon name="image-off" :size="18" /></span>
          </div>
          <div class="lf-field">
            <label>替代文字（alt）</label>
            <input type="text" :value="current.alt ?? ''" @input="patch({ alt: $event.target.value })" />
          </div>

          <div class="group-title">尺寸</div>
          <div class="size-row">
            <div class="lf-field">
              <label>宽度</label>
              <div class="size-input">
                <input
                  type="number"
                  min="0"
                  step="1"
                  :value="sizeParts(current.width).num"
                  :disabled="isContentUnit(sizeParts(current.width).unit)"
                  @change="patchSize('width', $event.target.value, sizeParts(current.width).unit)"
                />
                <select
                  :value="sizeParts(current.width).unit"
                  @change="patchSize('width', sizeParts(current.width).num, $event.target.value)"
                >
                  <option value="auto">auto</option>
                  <option value="fit-content">fit-content</option>
                  <option value="px">px</option>
                  <option value="em">em</option>
                  <option value="rem">rem</option>
                  <option value="%">%</option>
                </select>
              </div>
            </div>
            <div class="lf-field">
              <label>高度</label>
              <div class="size-input">
                <input
                  type="number"
                  min="0"
                  step="1"
                  :value="sizeParts(current.height).num"
                  :disabled="isContentUnit(sizeParts(current.height).unit)"
                  @change="patchSize('height', $event.target.value, sizeParts(current.height).unit)"
                />
                <select
                  :value="sizeParts(current.height).unit"
                  @change="patchSize('height', sizeParts(current.height).num, $event.target.value)"
                >
                  <option value="auto">auto</option>
                  <option value="fit-content">fit-content</option>
                  <option value="px">px</option>
                  <option value="em">em</option>
                  <option value="rem">rem</option>
                  <option value="%">%</option>
                </select>
              </div>
            </div>
          </div>
          <div class="lf-field">
            <label>填充方式</label>
            <select :value="current.fit ?? 'contain'" @change="patch({ fit: $event.target.value })">
              <option value="contain">contain（完整显示）</option>
              <option value="cover">cover（裁切填满）</option>
              <option value="fill">fill（拉伸）</option>
              <option value="none">none（原始尺寸）</option>
              <option value="scale-down">scale-down</option>
            </select>
          </div>

          <div class="group-title">位置与外观</div>
          <div class="lf-field">
            <label>所在区</label>
            <div class="seg">
              <button
                v-for="z in zones"
                :key="z.value"
                class="seg-btn"
                :class="{ active: (current.zone ?? 'left') === z.value }"
                @click="setBarItemZone(bar, current.id, z.value)"
              >
                {{ z.label }}
              </button>
            </div>
          </div>
          <div class="lf-field">
            <label>提示文字（tooltip）</label>
            <input type="text" :value="current.tooltip ?? ''" @input="patch({ tooltip: $event.target.value })" />
          </div>
          <div class="lf-field inline">
            <label>
              <input type="checkbox" :checked="current.visible !== false" @change="patch({ visible: $event.target.checked })" />
              显示
            </label>
          </div>
        </div>
      </template>

      <!-- ⑤ 分割线 -->
      <template v-else-if="current.kind === 'separator'">
        <div class="pane-head">
          <span class="ico"><LfIcon name="separator-horizontal" :size="13" /></span>
          <b>分割线编辑</b>
          <span class="grow" />
        </div>
        <div class="pane-body">
          <div class="size-row">
            <div class="lf-field">
              <label>厚度</label>
              <div class="size-input">
                <input
                  type="number"
                  min="1"
                  step="1"
                  :value="sizeParts(current.thickness).num"
                  @change="patchThickness('thickness', $event.target.value, sizeParts(current.thickness).unit)"
                />
                <select
                  :value="sizeParts(current.thickness).unit"
                  @change="patchThickness('thickness', sizeParts(current.thickness).num, $event.target.value)"
                >
                  <option value="px">px</option>
                  <option value="em">em</option>
                  <option value="rem">rem</option>
                </select>
              </div>
            </div>
            <div class="lf-field">
              <label>两端间距</label>
              <div class="size-input">
                <input
                  type="number"
                  min="0"
                  step="1"
                  :value="sizeParts(current.margin).num"
                  @change="patchThickness('margin', $event.target.value, sizeParts(current.margin).unit)"
                />
                <select
                  :value="sizeParts(current.margin).unit"
                  @change="patchThickness('margin', sizeParts(current.margin).num, $event.target.value)"
                >
                  <option value="px">px</option>
                  <option value="em">em</option>
                  <option value="rem">rem</option>
                </select>
              </div>
            </div>
          </div>
          <div class="lf-field">
            <label>颜色</label>
            <LfColorField :model="current.color ?? ''" @color="(c) => patch({ color: c })" />
          </div>
          <div class="lf-field">
            <label>所在区</label>
            <div class="seg">
              <button
                v-for="z in zones"
                :key="z.value"
                class="seg-btn"
                :class="{ active: (current.zone ?? 'left') === z.value }"
                @click="setBarItemZone(bar, current.id, z.value)"
              >
                {{ z.label }}
              </button>
            </div>
          </div>
          <p class="tip">分割线沿栏方向自动取横向或纵向；厚度 = 横线的宽 / 竖线的高。</p>
        </div>
      </template>
      </template>
    </section>
  </div>
</template>

<script setup>
import { computed, onMounted, ref } from 'vue'
import LfCommandEditor from './LfCommandEditor.vue'
import LfMenuNodeList from './LfMenuNodeList.vue'
import LfColorField from './LfColorField.vue'
import LfIconPicker from '../../components/icon/LfIconPicker.vue'
import { useConfigStore } from '../../stores/config'
import { useEditStore } from '../../stores/edit'
import { useKeysStore } from '../../stores/keys'
import { getView } from '../../config/views'
import { sizeParts as exprParts, sizeFromParts as exprFromParts } from '../../utils/cssSize'
import {
  selectBarItem,
  setBarItemZone,
  moveBarItem,
  removeBarItem,
  addBarItem,
  addMenuNode,
  setMenuNodeSub,
  setBarBackground,
  setBarSize,
  setZoneBackground,
} from '../../stores/actions'

const props = defineProps({
  /** 栏标识：topToolbar | statusbar | custom:<toolbarId>（旧写法 'toolbar' 自动映射） */
  barKey: { type: String, default: '' },
})

const config = useConfigStore()
const edit = useEditStore()
const keys = useKeysStore()

/** 兼容旧调用（bar="toolbar" → topToolbar） */
const bar = computed(() => (props.barKey === 'toolbar' ? 'topToolbar' : props.barKey))

const zones = [
  { value: 'left', label: '靠左' },
  { value: 'center', label: '中间' },
  { value: 'right', label: '靠右' },
]

const styles = [
  { key: 'icon', label: '仅图片' },
  { key: 'text', label: '仅文本' },
  { key: 'icon-text', label: '图片+文本' },
]

const title = computed(() => config.barLabel(bar.value))
const items = computed(() => config.barList(bar.value))
const selectedId = computed(() => edit.selectedBarItem[bar.value] ?? '')
const current = computed(() => items.value.find((i) => i.id === selectedId.value) ?? null)

/** 栏本身的配置对象（背景色 / 每区背景色都在这里） */
const barObject = computed(() => config.barObject(bar.value) ?? {})

/** 整条栏背景色（组件只发域动作，不直连 store） */
function patchBarBackground(color) {
  setBarBackground(bar.value, color)
}

/**
 * 切换视图条目内嵌的 view。
 * 必须同时处理 instanceKey：从多实例（如 search 带 searchBox）切到单例时，
 * 残留的 key 会让「配套变量 key」下拉被 v-if 隐藏 —— 用户看不到也删不掉。
 */
function chooseViewKey(viewKey) {
  if (!current.value) return
  const def = getView(viewKey)
  const multi = def?.mode === 'multi'
  patch({
    viewKey,
    instanceKey: multi ? (current.value.instanceKey ?? keys.list[0]?.key ?? null) : null,
  })
}

/** 某个区的背景色：走域动作 */
function patchZoneBackground(zone, color) {
  setZoneBackground(bar.value, zone, color)
}

/** 栏级页签：条目 / 背景 */
const subTabs = [
  { key: 'items', label: '条目', icon: 'list' },
  { key: 'bar', label: '栏', icon: 'palette' },
]
const subTab = ref('items')

const currentMenuNode = computed(() => {
  const item = current.value
  if (!item || item.kind !== 'menu' || !edit.selectedMenuNodeId) return null
  return config.findMenuNode(item.id, edit.selectedMenuNodeId, bar.value)
})

/* ── 视图条目的 view 选择 ── */
const viewOptions = computed(() => config.viewOptions(current.value ? `bar:${bar.value}:${current.value.id}` : ''))
const currentDef = computed(() => (current.value?.viewKey ? getView(current.value.viewKey) : undefined))
const keyList = computed(() => keys.list)

function itemsOf(zone) {
  return items.value.filter((i) => (i.zone ?? 'left') === zone)
}

function kindLabel(kind) {
  if (kind === 'menu') return '菜单'
  if (kind === 'view') return '视图'
  if (kind === 'image') return '图片'
  if (kind === 'separator') return '分割线'
  return '按钮'
}

/** 类型图标（编辑器列表用图标表示类型，不再用文字徽标） */
function typeIcon(kind) {
  if (kind === 'menu') return 'menu'
  if (kind === 'view') return 'layout-panel-left'
  if (kind === 'image') return 'image'
  if (kind === 'separator') return 'separator-horizontal'
  return 'mouse-pointer-click'
}

/**
 * 条目显示名：
 *  - 视图条目没有自定义文本 → 用**视图名**（如「对话」「文件树」），而不是「视图」二字；
 *  - 菜单显示**顶层名**（item.label）；按钮显示**按钮名**。
 */
function itemTitle(item) {
  if (item.kind === 'separator') return '分割线'
  if (item.kind === 'image') {
    return (item.alt ?? '').trim() || (item.label ?? '').trim() || '图片'
  }
  if (item.kind === 'view') {
    if (item.label) return item.label
    const def = getView(item.viewKey)
    return def?.label ?? (item.viewKey ? `未知视图(${item.viewKey})` : '未选择视图')
  }
  const name = (item.label ?? '').trim()
  return name || (item.kind === 'menu' ? '未命名菜单' : '未命名按钮')
}

/** 尺寸值 → { num, unit }（px / em / rem / % / auto / fit-content） */
function sizeParts(v) {
  return exprParts(v)
}

/** 是否「内容驱动」单位（无需数字） */
function isContentUnit(unit) {
  return unit === 'auto' || unit === 'fit-content'
}

/** 写回尺寸（存储口径 = cssSize#sizeFromParts） */
function patchSize(key, num, unit) {
  const v = exprFromParts(num, unit)
  if (v === null) return
  patch({ [key]: v })
}

/**
 * 分割线厚度 / 间距：只接受 px/em/rem，且必须 > 0
 * （0 / auto / 百分比会让分割线不可见，编辑器不提供）。
 */
function patchThickness(key, num, unit) {
  const v = exprFromParts(num, unit)
  if (v === null) return
  patch({ [key]: v })
}

/* ── 整条栏厚度（栏级，不是条目）── */
const barSizeParts = computed(() => exprParts(barObject.value.size ?? 'auto'))
const barSizeIsContent = computed(() => isContentUnit(barSizeParts.value.unit))

function patchBarSizeNum(num) {
  const v = exprFromParts(num, barSizeParts.value.unit)
  if (v !== null) setBarSize(bar.value, v)
}

function patchBarSizeUnit(unit) {
  if (isContentUnit(unit)) {
    setBarSize(bar.value, unit)
    return
  }
  const fallbackNum = barSizeParts.value.num || (unit === 'px' ? 30 : 1)
  const v = exprFromParts(fallbackNum, unit)
  if (v !== null) setBarSize(bar.value, v)
}

function nextZone(zone) {
  const idx = zones.findIndex((z) => z.value === zone)
  return zones[Math.min(zones.length - 1, idx + 1)].value
}

function prevZone(zone) {
  const idx = zones.findIndex((z) => z.value === zone)
  return zones[Math.max(0, idx - 1)].value
}

function nextZoneLabel(zone) {
  return zones.find((z) => z.value === nextZone(zone))?.label ?? ''
}

function prevZoneLabel(zone) {
  return zones.find((z) => z.value === prevZone(zone))?.label ?? ''
}

/**
 * 条目列表变化后保证有选中项（不落到空面板）。
 * 原为 `watch(items, { immediate: true })` —— 改为挂载兜底 + 动作内收敛
 * （`stores/actions#removeBarItem` 已选中同区首项），不侦听 state（§4.2 禁 watch）。
 */
function ensureSelection() {
  const list = items.value
  if (!list.some((i) => i.id === selectedId.value)) {
    edit.selectedBarItem[bar.value] = list[0]?.id ?? ''
  }
}
onMounted(ensureSelection)

function patch(obj) {
  if (!current.value) return
  config.patchBarItem(bar.value, current.value.id, obj)
}

function patchMenu(obj) {
  if (!current.value || !currentMenuNode.value) return
  config.patchMenuNode(bar.value, current.value.id, currentMenuNode.value.id, obj)
}
</script>

<style scoped>
.bar-editor {
  display: flex;
  min-height: 0;
  height: 100%;
  width: 100%;
}

.img-preview {
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: 56px;
  padding: 8px;
  border: 1px dashed var(--lf-border);
  border-radius: 6px;
  background: var(--lf-bg);
}

.img-preview img {
  max-width: 100%;
  max-height: 120px;
  object-fit: contain;
}

.img-empty {
  color: var(--lf-text-weak);
}

.be-left {
  flex: none;
  width: 264px;
  display: flex;
  flex-direction: column;
  border-right: 1px solid var(--lf-border);
  background: #fbfcfe;
  min-height: 0;
}

.be-right {
  flex: 1;
  min-width: 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
}

.be-empty {
  flex: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  color: var(--lf-text-weak);
  font-size: 12px;
  padding: 24px;
  text-align: center;
}

/* 栏级页签：条目 / 背景 */
.be-subtabs {
  flex: none;
  display: flex;
  gap: 2px;
  padding: 5px 8px;
  border-bottom: 1px solid var(--lf-border);
  background: #f7f9fc;
}

.be-subtab {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 24px;
  padding: 0 12px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--lf-text-weak);
  font-size: 11px;
  cursor: pointer;
}

.be-subtab.active {
  background: #fff;
  color: var(--lf-accent);
  font-weight: 600;
  box-shadow: 0 1px 3px rgba(20, 30, 50, 0.12);
}

/* 背景页签 */
.be-bg {
  flex: 1;
  min-height: 0;
  overflow: auto;
  padding: 12px;
}

.bg-group {
  border: 1px solid var(--lf-border);
  border-radius: 8px;
  padding: 10px;
  margin-bottom: 10px;
  background: #fff;
}

.bg-zones {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 10px;
}

.bg-zones .bg-group {
  margin-bottom: 0;
}

/* ── 按钮编辑器：两列表单 ── */
.form-cols {
  display: flex;
  gap: 16px;
  align-items: flex-start;
}

.form-cols .col {
  flex: 1;
  min-width: 0;
}

/* ── 菜单编辑器：左树 / 中编辑 / 右外观 ── */
.menu-split {
  flex: 1;
  min-height: 0;
  display: flex;
}

.ms-tree,
.ms-edit,
.ms-own {
  display: flex;
  flex-direction: column;
  min-height: 0;
  min-width: 0;
}

.ms-tree {
  flex: none;
  width: 280px;
  border-right: 1px solid var(--lf-border);
  background: #fbfcfe;
}

.ms-edit {
  flex: 1;
}

.ms-own {
  flex: none;
  width: 262px;
  border-left: 1px solid var(--lf-border);
  background: #fbfcfe;
}

.ms-title {
  flex: none;
  height: 28px;
  display: flex;
  align-items: center;
  padding: 0 10px;
  font-size: 11px;
  font-weight: 600;
  color: var(--lf-text-weak);
  border-bottom: 1px solid var(--lf-border);
  background: #f7f9fc;
}

.ms-body {
  flex: 1;
  min-height: 0;
  overflow: auto;
  padding: 8px 10px;
}

.pane-head {
  flex: none;
  display: flex;
  align-items: center;
  gap: 6px;
  height: 30px;
  padding: 0 8px;
  border-bottom: 1px solid var(--lf-border);
  background: #fbfcfe;
  font-size: 11px;
}

.pane-head .grow {
  flex: 1;
}

.pane-body {
  flex: 1;
  min-height: 0;
  overflow: auto;
  padding: 10px;
}

.pane-foot {
  flex: none;
  display: flex;
  gap: 5px;
  padding: 6px;
  border-top: 1px solid var(--lf-border);
  background: #fbfcfe;
  flex-wrap: wrap;
}

.pane-foot .lf-btn {
  display: inline-flex;
  align-items: center;
  gap: 3px;
}

.pane-head .kind-tag {
  font-size: 10px;
  color: var(--lf-accent);
  background: var(--lf-accent-soft);
  border-radius: 8px;
  padding: 1px 7px;
}

.zone-title {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 10px;
  color: var(--lf-text-weak);
  padding: 8px 10px 4px;
  font-weight: 600;
}

.zone-title .zcount {
  color: var(--lf-accent);
  background: var(--lf-accent-soft);
  border-radius: 8px;
  padding: 0 5px;
}

.zone-empty {
  font-size: 10px;
  color: var(--lf-text-weak);
  padding: 0 10px 4px;
}

.item-row {
  display: flex;
  align-items: center;
  gap: 4px;
  height: 28px;
  padding: 0 6px 0 10px;
  border-radius: 6px;
  cursor: pointer;
}

.item-row:hover {
  background: var(--lf-tree-hover);
}

.item-row.selected {
  background: var(--lf-select);
  box-shadow: inset 2px 0 0 var(--lf-select-border);
}

.item-row .type {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 18px;
  height: 18px;
  flex: none;
  border-radius: 4px;
  color: var(--lf-accent);
  background: var(--lf-accent-soft);
}

.item-row .lbl {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.mini {
  width: 20px;
  height: 20px;
  border: none;
  border-radius: 4px;
  background: transparent;
  color: var(--lf-text-weak);
  font-size: 10px;
  line-height: 1;
}

.mini:hover:not(:disabled) {
  background: #e2e7f0;
  color: var(--lf-accent);
}

.mini.danger:hover {
  background: #ffeaea;
  color: #d33;
}

.icon-row {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.icon-line {
  display: flex;
  align-items: center;
  gap: 6px;
}

.icon-line input {
  flex: 1;
  min-width: 0;
  height: 25px;
  border: 1px solid var(--lf-border-strong);
  border-radius: 5px;
  padding: 0 6px;
}

.icon-preview {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 26px;
  height: 25px;
  border: 1px dashed var(--lf-border-strong);
  border-radius: 5px;
  color: var(--lf-accent);
  flex: none;
}

.size-row {
  display: flex;
  gap: 10px;
}

.size-row .lf-field {
  flex: 1;
}

/* 宽 / 高：数值 + 单位（px / %） */
.size-input {
  display: flex;
  align-items: center;
  gap: 4px;
}

.size-input input {
  flex: 1;
  min-width: 0;
  height: 26px;
  padding: 0 8px;
  border: 1px solid var(--lf-border-strong);
  border-radius: var(--lf-radius);
  background: #fff;
  width: 100%;
}

.size-input select {
  flex: none;
  width: 58px;
  height: 26px;
  padding: 0 4px;
  border: 1px solid var(--lf-border-strong);
  border-radius: var(--lf-radius);
  background: #fff;
}

/* 分段选择（所在区 / 按钮样式）：必须有容器底 + 选中态，否则分不清选中的是哪个 */
.seg {
  display: inline-flex;
  gap: 2px;
  padding: 3px;
  border-radius: 8px;
  background: #eef1f6;
}

.seg-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 4px;
  height: 24px;
  padding: 0 12px;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  color: var(--lf-text-weak);
  font-size: 11px;
  cursor: pointer;
}

.seg-btn:hover {
  color: var(--lf-accent);
}

.seg-btn.active {
  background: #fff;
  border-color: var(--lf-accent);
  color: var(--lf-accent);
  font-weight: 600;
  box-shadow: 0 1px 3px rgba(20, 30, 50, 0.14);
}

.desc {
  display: flex;
  align-items: center;
  gap: 5px;
  font-size: 10px;
  color: var(--lf-text-weak);
  margin: 4px 0 0;
}

.mn-label-row {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  margin-bottom: 8px;
}

.mn-label-row input[type='text'] {
  flex: 1;
  min-width: 120px;
  height: 26px;
  padding: 0 8px;
  border: 1px solid var(--lf-border-strong);
  border-radius: var(--lf-radius);
}

.mn-label-row .icon-input {
  flex: none;
  width: 120px;
}

.mn-sub-row {
  margin-bottom: 8px;
}

.tip {
  font-size: 10px;
  color: var(--lf-text-weak);
  line-height: 1.6;
  margin: 4px 0 0;
}

.group-title {
  display: flex;
  align-items: center;
  gap: 6px;
  font-weight: 600;
  font-size: 11px;
  margin: 10px 0 8px;
  color: var(--lf-text);
}

.group-title::before {
  content: '';
  width: 3px;
  height: 12px;
  border-radius: 2px;
  background: var(--lf-accent);
}
</style>
