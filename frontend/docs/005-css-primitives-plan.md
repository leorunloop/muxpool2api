# P1-3 页面级全局 CSS 收敛方案（提案，未实施）

状态：**方案待确认**。本轮（Batch 2）只记录现状与迁移路径，不改样式结构。
范围：`frontend/src/views/*/*.css` 与 `src/components/**/*.css`，以及 `main.css` 中的共享令牌与基础件。

## 一、现状量化

| 指标 | 数值 |
| --- | --- |
| 页面级 CSS 文件 | 10 个（views 8 + 组件 2） |
| 页面级 CSS 行数合计 | 7606 行 |
| 重复的「1px 边框 + 令牌色」声明 | 81 处 |
| “表格”基类定义 | 6 处（`.ap-table`/`.mx-table`/`.kx-table`/`.ux-table`/`.st-table`/`.ax-table` 族） |

每个页面都自建了一套前缀（`ap-` 账号池、`mx-` 模型、`kx-` Key、`ux-` 用量、`tx-` 任务、
`ax-` 智能体、`sx-` 设置、`md-` 媒体），各自重复实现按钮、输入、表格、状态徽标、
分页与底部统计条。`.ax-btn` 10 次、`.mx-table` 10 次、`.md-badge` 12 次的出现次数即为证据。

## 二、拟抽的 7 个原语

放进 `src/styles/primitives.css`，全部只用 `main.css` 现有令牌，不新增颜色。

1. `.mp-btn` — 高度/内边距/圆角/边框/悬停/禁用/`--sm` 紧凑态 + `is-primary` / `is-danger` / `is-ghost`。
   覆盖 `ap-btn`、`mx-btn`、`kx-btn`、`ux-btn`、`tx-btn`、`ax-btn`、`sx-btn`、`md-btn`。
2. `.mp-field` — 输入/下拉统一：`h-7`、内边距、边框、聚焦环、占位色、`select` 图标位。
   覆盖 `tx-field-input`、`sx-input`、`md-input`、`kx-input` 等 6 个族的 81 处边框声明。
3. `.mp-table` — 表头粘性、行高、分隔线、hover、选中、单元格对齐与省略号。
   覆盖 6 套表格族；列宽仍由各页面 `colgroup` 控制。
4. `.mp-badge` — 状态徽标（success/warning/danger/info/muted 五档），带 `data-tone`。
   覆盖 `md-badge`、`ux-grant-badge`、`tx-status`、`kx-badge` 等。
5. `.mp-tabs` — 页签条（下划线态 + 计数气泡），供账号池 `ChannelTabs` 与设置/任务复用了同一结构时使用。
6. `.mp-toolbar` — 工具条（左筛选/右动作、`gap` 与分隔线），与 `tab` 组合。
7. `.mp-footer` — 底部统计条 + 分页（上一页/下一页/页码/每页条数）。

以下**不下沉**：页面独有的布局骨架（`ap-upper-panel`、`ux-grid`、`sx-form-grid`）、
图表容器与 Markdown/日志渲染样式——它们是页面特征，收进原语会制造新的耦合。

## 三、迁移顺序（每步独立可回滚）

1. 落地 `primitives.css` 与原语样式（不接入页面，先加视觉快照对照）。
2. 账号池（`ap-`）→ 原语；删除重复声明，保留布局类。
3. 模型 / Key / 用量（`mx-`、`kx-`、`ux-`）。
4. 任务 / 智能体 / 设置 / 媒体（`tx-`、`ax-`、`sx-`、`md-`）。
5. 清理未被引用的选择器（用 `grep` 反查类名出现次数），跑四门禁 + 截图对照。

## 四、验收标准

- 页面级 CSS 行数从 7606 降到 5000 以下，重复边框声明从 81 处降到 20 处以内；
- 四门禁通过（0 any / 0 ts-ignore / 0 console.log / 0 eslint warning）；
- 8 个页面在 1512× 与 1024× 宽度下与当前视觉一致（截图对照，允许 ≤2px 的行高差异）；
- `main.css` 令牌零新增；深色模式自动生效（原语只用令牌与 `color-mix()`）。

## 五、风险

- 表头粘性在 `overflow` 容器下差异敏感，迁移时逐页截图核对；
- 页面级 `scoped`/非 scoped 混用，抽取后需确认选择器优先级不会互相覆盖；
- 原语命名若与 Element/Vant 等未来引入的库冲突，统一保留 `mp-` 前缀避让。
