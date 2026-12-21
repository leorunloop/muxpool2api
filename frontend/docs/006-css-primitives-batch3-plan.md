# Batch 3 设计方案：全局页面 CSS 收敛为 `styles/primitives/`

> 状态：**待确认，未改任何代码**。基线为 2026-12-14 15:47 实测（`main` 工作树，`frontend/`）。
> 目标：把 8 份页面 CSS 中重复的「骨架/密度/状态」模式沉淀为带 `mp-` 前缀的原语，页面文件只留页面独有布局。
> 命名规范沿用全小写 `muxpool2api`，类名一律小写短横线。

---

## 1. 现状盘点（实测，不是估算）

| 页面 | 类前缀 | 行数 | 规则数 | 类名数 | gzip | 页面自有行 | 命中子组件行 |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| accounts | `ap-` | 186 | 24 | 20 | 4.3 kB | 186 | 0 |
| media | `md-` | 627 | 85 | 69 | 2.0 kB | 627 | 0 |
| agents | `ax-` | 681 | 88 | 62 | 2.1 kB | 373 | 309 |
| keys | `kx-` | 849 | 106 | 80 | 2.5 kB | 361 | 489 |
| tasks | `tx-` | 892 | 119 | 86 | 2.5 kB | 386 | 507 |
| settings | `sx-` | 993 | 137 | 86 | 2.7 kB | 205 | 789 |
| usage | `ux-` | 1073 | 138 | 108 | 2.8 kB | 396 | 678 |
| models | `mx-` | 1113 | 146 | 105 | 3.2 kB | 487 | 627 |
| **合计** | — | **6414** | **843** | **616** | **20.1 kB** | **3015** | **3399** |

关键事实（决定边界）：

- **53%（3399 行）选择器只命中 `src/components/**` 里的类**，页面模板里根本没有这些类名。它们之所以生效，是因为 8 份页面 CSS 都是在 `<script setup>` 里 `import './x.css'`，编译成全局样式。
- 这些「借页面 CSS 过日子」的子组件集中在：settings 73 类 / usage 79 / keys 51 / models 65 / tasks 56 / agents 32（每个页面各自 `src/components/<page>/*`）。**任何直接给页面 CSS 加 `scoped` 的改法都会一次性打掉一半以上样式**——这是本批次最大风险点，必须先下沉再 scoped。
- `main.css` 现有 398 行，只有 `@layer base` 与 `@layer utilities`；已存在原语 `mp-btn`(+`-sm`/`-ghost`)、`mp-dot`(+4 态)、`mp-mono`/`mp-sans`、`mp-scroll`/`mp-no-scrollbar`、`mp-select`/`mp-select-base`、`mp-panel`、`mp-page-size`、`mp-spin`。新原语必须延续这套命名，不能另起第二套。
- 用「类名 grep 不到」判定死代码不可行：`is-running`/`is-queued`/`is-missing` 等是 `'is-' + status` 动态拼出来的。

---

## 2. 高频重复模式

| 模式 | 出现次数 | 分布 | 处理决定 |
| --- | ---: | --- | --- |
| `border: 1px solid var(--border-*)` | 83（`border-default` 58） | 8 页卡片/表格/输入框混用 | 收进 `mp-panel`/`mp-table`/`mp-input` 三个原语，页面不再写边框 |
| `background: var(--bg-surface)` | 67 | 8 页 | 同上；`--bg-subtle` 38 次进 `mp-panel-head` 与表格 `thead` |
| `display: flex` | 169 | 8 页 | **不提炼**：Tailwind `flex items-center gap-*` 已覆盖，再提炼等于造第二套布局语义 |
| `display: grid` | 33 | 8 页骨架 | **不提炼**：留在页面文件（`ap-page`/`ux-grid`/`mx-matrix` 这类比例是页面独有的） |
| `font-size: 11.5px` | 75 | 表格/说明文字/单位 | 收敛成 `mp-num`（等宽数字）与 `mp-caption`（11.5px + 次要色）两个 utility |
| `color-mix(...)` | 81 | hover/active 底色 | 收进原语的 `:hover`/`:active`/`.is-active` 分支，页面不再手写透明度混合 |
| `border-radius: 8px` | 30 | 卡片 | 进 `mp-panel`；`6px` 的表头/按钮走各自原语 |
| `position: sticky` | 7 | 全部是表格 `thead` | 进 `mp-table` 的 `.mp-table-head.is-sticky`，含安全区偏移 |
| `--text-muted` + 12px 说明行 | 41 | 各页 footer/空态 | 进 `mp-footer`/`mp-empty` |

家族行数（页面自有 / 子组件命中）：

| 家族 | 合计 | 页面自有 | 子组件命中 | 覆盖页 |
| --- | ---: | ---: | ---: | ---: |
| metric | 653 | 459 | 194 | 8 |
| button | 554 | 345 | 209 | 7 |
| field | 414 | 227 | 187 | 7 |
| panel | 369 | 177 | 192 | 8 |
| badge | 307 | 74 | 233 | 6 |
| tabs | 297 | 297 | 0 | 5 |
| table | 285 | 38 | 247 | 6 |
| switch | 263 | 76 | 187 | 5 |
| footer | 173 | 119 | 54 | 8 |
| drawer | 132 | 0 | 132 | 2 |
| empty | 129 | 77 | 52 | 7 |
| toolbar | 74 | 50 | 24 | 5 |
| modal | 28 | 28 | 0 | 1 |

「子组件命中」远高于「页面自有」的家族（table / badge / switch / drawer）说明：**这些样式本来就该住在组件里**，不该先提炼成全局原语再被页面引用。

---

## 3. 拟沉淀的原语清单（`src/styles/primitives/`）

前缀统一 `mp-`；每个文件一个家族；全部包在 `@layer components`，让 Tailwind utilities 仍可覆盖。

| 文件 | 类名 | 职责 | 覆盖页 | 预计删减 | 原语行数 |
| --- | --- | --- | ---: | ---: | ---: |
| `surface.css` | `.mp-panel`、`.mp-panel-head/-body/-foot`、`.mp-panel-title` | 卡片骨架：边框+表面色+圆角+分区分隔 | 8 | 240 | 70 |
| `metric.css` | `.mp-metrics`、`.mp-metric`、`-value/-unit/-sub/-delta` | 指标条：等宽数字、单位对齐、涨跌色、栅格 | 8 | 420 | 120 |
| `button.css` | `.mp-btn`（沿用）、`.is-primary/.is-danger/.is-ghost/.is-block/.mp-btn-sm` | 表格内小操作、工具栏、抽屉底部按钮 | 7 | 380 | 90 |
| `field.css` | `.mp-input`、`.mp-select`（吸收 `mp-select-base`）、`.mp-field`、`.mp-field-label`、`.mp-search` | 28px 高输入/下拉，含 focus 环与前置图标留白 | 7 | 280 | 90 |
| `table.css` | `.mp-table`、`.mp-table-head.is-sticky`、`.mp-th`、`.mp-td`、`.is-num/.is-actions` | 9 列表格：表头吸顶、单元格断词、操作列贴右 | 6 | 210 | 85 |
| `badge.css` | `.mp-badge`、`.is-ok/.is-warn/.is-danger/.is-muted/.mp-pill` | 状态药丸、渠道标签、计数徽标 | 6 | 210 | 65 |
| `tabs.css` | `.mp-tabs`、`.mp-tab`、`.is-active`、`.mp-tab-count` | 页签条（含 usage 6 页签、settings 11 页签） | 5 | 230 | 70 |
| `switch.css` | `.mp-switch`、`.mp-check` | 开关与复选（含禁用/只读） | 5 | 190 | 60 |
| `footer.css` | `.mp-footer`、`.mp-pager`、`.mp-page-size`（沿用） | 表格页脚：计数、页大小、翻页钮 | 8 | 120 | 40 |
| `toolbar.css` | `.mp-toolbar`、`.mp-toolbar-sep` | 工具栏高度/间距/分隔线 | 5 | 55 | 25 |
| `drawer.css` | `.mp-drawer`、`.mp-sheet`、`.mp-sheet-head/-body/-foot` | 抽屉骨架（Teleport 安全，见 §4） | 2 | 95 | 55 |
| `empty.css` | `.mp-empty`、`.mp-empty-icon` | 空态/加载态占位 | 7 | 95 | 30 |
| `main.css`（utilities 追加） | `.mp-num`、`.mp-caption`、`.mp-ellipsis` | 等宽数字、11.5px 说明、单行截断 | 8 | 80 | 25 |

合计可删 **≈ 2605 行**，新增原语 **≈ 825 行** → 6414 → **≈ 4,600 行（-28%）**；gzip 因重复度高，预计 20.1 kB → **15~16 kB（-23% 左右）**，收益小于行数收益，这是正常的（压缩器已经在做这件事）。

`modal`（28 行，仅 media 的模型选择弹窗）**不提炼**，留在页面/组件内——单页一次性样式做成全局原语只会增加耦合面。

---

## 4. 样式边界

### 4.1 三层归属

| 层 | 位置 | 引入方式 | 允许内容 |
| --- | --- | --- | --- |
| 原语 | `src/styles/primitives/*.css` | `main.css` 里 `@import`，全局 | 只放 `mp-*` 类；唯一允许的元素选择器是 `.mp-table thead th` 这类「组件内聚」选择器 |
| 页面骨架 | `src/views/<page>/<page>.css` | 改为 `<style scoped src="./x.css">` | 页面栅格比例、区块间距、专属布局（如 `ap-upper-panel`、`ux-grid`、`mx-matrix`、`kx-columns`） |
| 组件 | `src/components/<page>/*/index.vue` | 组件内 `<style scoped>` | 该组件自己的类（当前从页面 CSS 借用的 3399 行整体搬下来） |

### 4.2 必须保留全局的例外（Teleport / 挂到 body）

| 类名 | 使用方 | 原因 |
| --- | --- | --- |
| `.mp-drawer`、`.mp-sheet*` | quota-drawer、models/chat-drawer、keys/integration-guide-drawer | `Teleport to="body"`，scoped 的 `data-v` 属性不在 DOM 上 |
| `.mp-popover` | account-pool/row-inspector | reka-ui Popover 内容 Teleport |
| `.mp-modal` | models/model-selection-dialog、common/confirm-dialog | Dialog 内容 Teleport |
| `.mp-toast` | vue-sonner `Toaster` | 挂在应用树外 |
| `.mp-scroll`、`.mp-no-scrollbar`、`.mp-spin` | 多处 | 已是全局 utility，保持 |

这些类只允许出现在 `primitives/` 里，页面文件禁止再定义；暗色模式靠 `:root` 上的 CSS 变量，Teleport 出去也照常生效（这点已由 Batch 2 的 drawer 验证）。

### 4.3 允许 `:deep()` 的白名单

只允许「页面骨架 → 子组件根节点」一层穿透，且必须写明理由：

1. `accounts.css`：`.ap-panel :deep(.mp-table)` 调整表格与面板内边距（表格是子组件根）；
2. `keys.css`：`.kx-drawer :deep(.mp-sheet-foot)` 对齐抽屉底栏（抽屉 Teleport 且为子组件）；
3. `usage.css`：`.ux-grid :deep(.mp-panel)` 统一二级卡片间距。

穿透两层以上一律视为「该规则应下沉到组件」，不得用 `:deep()` 堆叠。

### 4.4 明确不改动

- `main.css` 的 `@layer base`（`body`、`:focus-visible`、滚动条基础）与既有 token 变量；
- `src/components/ui/*`（button/input/card/sheet/dialog/badge 已基于 token，改它们属于组件库演进，不在本批）；
- 图表（echarts 容器）与 markdown 正文排版；
- 组件内联 Tailwind 工具类（169 处 flex 等）。

---

## 5. 迁移排期（3 批，风险从低到高）

每批内部固定 4 步，**顺序不可颠倒**（否则会重演「scoped 一开、样式全丢」）：

1. 落地本批原语（先给旧类做别名，保证零视觉变化）；
2. 把子组件命中的规则搬进对应组件的 `<style scoped>`（原语已达标的直接删）；
3. 页面 CSS 改 `<style scoped src>` 并删掉已迁移规则；
4. 全量门禁 + 明暗两套截图比对。

| 批次 | 页面 | 页面 CSS 前→后 | 新增原语 | 该批结束样式总量 | 主要核对点 |
| --- | --- | --- | ---: | ---: | --- |
| 第 1 批（低危） | accounts + media + agents | 1494 → 1050 | surface/metric/footer/empty/button/field（+440） | ≈1490 | accounts 9 列表格与四指标；media 表单两列；agents 客户端卡片——三页几乎无子组件样式借用（0/0/309），先把「无借用」的路径跑通 |
| 第 2 批（中危） | keys + tasks | 1741 → 1000 | table/badge/tabs/toolbar/switch（+300） | ≈1740（累计 740 原语） | keys 抽屉（Teleport）+ 集成引导；tasks 代理槽表格、增长条；表格吸顶 + 横向滚动 |
| 第 3 批（高危） | settings + usage + models | 3179 → 1700 | drawer/typography（+85） | ≈2425（累计 825 原语） | settings 11 页签、usage 6 页签 + 图表 + 授予表、models 矩阵吸顶与 146 条规则；同时收口 `lib/coerce.ts` |

合计结束：页面 **3750 行 + 原语 825 行 ≈ 4575 行**（-29%）。

每批回归核对清单（固定六项）：

1. 明/暗两套：`html[data-theme=dark]` 下 8 页逐页截图比对；
2. 表格横向滚动：1280 与 1648 两档宽度，表头吸顶不脱位、操作列不重叠；
3. 抽屉/弹窗层级：drawer 60 / overlay 55 / popover 70 / toast 最高，且暗色 token 生效；
4. 焦点可见：按钮、输入、页签、表格行 `:focus-visible` 有 2px 环；
5. 重复声明计数：`border:1px solid var(--border-*)`、`background:var(--bg-surface)`、`font-size:11.5px` 三组各自降 ≥50%；
6. 门禁：`pnpm lint`、`pnpm typecheck`、`pnpm test`、`pnpm build`，首屏 gzip 不上升。

---

## 6. 两项收口是否并入第 3 批

### 6.1 `lib/coerce.ts` 补边界单测 —— 建议并入第 3 批

现状 13 个助手：`asRecord`、`asRows`、`asTrimmedText`、`asLooseText`、`asTextOrNumber`、`asStrictBool`、`asBoolOr`、`asNumberFromInput`、`asCoercedNumber`、`asNumberOrNull`、`asCoercedNumberOrNull`、`asTrimmedTextList`、`asRawTextList`。

**当前零直接覆盖**：`tests/` 下 37 个测试文件没有一个 `import '@/lib/coerce'`，只有 7 个 `features/*/normalize.ts` 间接使用它。所以这项不是「补齐」，而是从 0 建立契约。

建议补 4 类边界，共约 34 个断言：

- 空值族：`null` / `undefined` / `''` / `'   '` 的返回值必须逐一对表（当前 `asNumberOrNull('   ')` 返回 `0` 而不是 `null`，这是隐藏坑，测试先钉住再决定改不改）；
- 数字族：`0`、`-0`、`NaN`、`Infinity`、`'12abc'`、`'0x10'`；
- 布尔族：`'TRUE'`、`'yes'`、`'on'`、`1`、`'2'`；
- 列表族：`[' a ', '', null]`、非数组、嵌套数组。

### 6.2 `features/accounts/shared/normalize.ts` 的本地 `asXxx` 能否并入

实际是 **6 个**（不是 3 个）：`asString`(42 处)、`asNumber`(152)、`asBoolean`(23)、`asMilliseconds`(8)、`asNonNegativeSeconds`(2)、`asPackages`(3)。

| 本地函数 | 与 coerce 对比 | 结论 |
| --- | --- | --- |
| `asString` | coerce 只有 `asTrimmedText`（空回 `''`）与 `asTextOrNumber`，没有「空回 null」语义 | 可并入：coerce 新增 `asStringOrNull`，42 处调用改 import |
| `asNumber` | 与 `asNumberOrNull` 等价，唯一差异是纯空白串（`'   '`）：本地回 `null`，coerce 回 `0` | 可并入：先给 `asNumberOrNull` 加 `trim()===''` 守卫（同时修掉 6.1 的坑），152 处调用改 import |
| `asBoolean` | 比 `asBoolOr` 宽：接受数字、`yes/on/enabled` | **暂不并入**：语义更宽，直接换会改变渠道适配器的解析结果；若要与 coerce 统一，应提升为 `asLooseBool` 并单独补测试 |
| `asMilliseconds` / `asNonNegativeSeconds` | 秒/毫秒推断、负值归零 | **不并入**：accounts 上游时间口径专属逻辑 |
| `asPackages` | 套餐数组结构校验 | **不并入**：领域对象 |

净收益：删 2 个函数约 35 行，152 处调用统一到 coerce；风险低（单模块内），但要在同一批里跑 `tests/accountsRain.test.ts` 等 40+ 用例。**建议与第 3 批一起做**，因为第 3 批会改 usage/models 的 normalize，改动面重叠。

---

## 7. 验收与风险

验收（每批独立成立）：六项核对全绿 + 页面 CSS 行数不超过目标 5% + 原语文件不超过上表行数 10%。

风险与对策：

1. **scoped 化打掉子组件样式**（最高）：先下沉 3399 行再 scoped；每批第 3 步前必须跑一次「去掉 import、加 scoped」的干跑截图，等价性通过才继续。
2. **`:deep()` 泛滥**：白名单只留 3 处，超出说明规则该进组件。
3. **gzip 收益小于行数收益**：对外只承诺「行数与重复声明下降」，体积作为观察项。
4. **动态类名误删**：`is-*` 状态类一律保留语义，改为在原语里提供 `tone` API（`mp-badge` 的 `--tone` 变量），不做 grep 删除。
