---
name: ai-gateway-console-design
description: Console 桌面与移动工作区的导航、概览图表、密集列表及编辑表单的明暗主题呈现规范。
---

# Console 界面设计规范

> 状态：当前。适用于 Console，不适用于项目网站或文档。

## 1. 范围与优先级

- [MUST] 本规范只约束 Console 的视觉与交互呈现，不定义业务字段、接口或权限。
- [MUST] 冲突时依次保护用户要求、可访问性、可用性、项目组件约定和装饰效果。

## 2. 表达与读者

- [SHOULD] 面向反复比较数据与调整配置的读者，让标题、图表和表格共享左边线，数字沿列对齐。
- [SHOULD] 文案使用直接的动作与结果描述，不在界面展示实现机制或设计推理。

## 3. 页面结构与构图

- [MUST] 工作区复用 `ConsoleLayout`。桌面端采用低铬双作用域（`Personal` / `Admin`）可折叠侧栏轨（支持快捷键 `[` 在展开态与图标窄轨间切换）：顶部放品牌、作用域切换与命令面板入口（`⌘K` / `Ctrl+K`），中部导航可独立滚动（管理作用域按 5 个扁平二级任务域组织），底部保留账户与偏好入口。
  进入 `useIsMobile` 窄屏断点时，品牌与账户移到页首，常用入口通常固定在底部，正文末尾为导航与设备安全区留出高度。宽度不超过 24rem 时，常用入口在页首品牌行下方随正文滚动，不覆盖图表时段与操作。
- [SHOULD] 局部导航在同一侧栏或工作区内部分区导航（如系统设置 `/admin/system/*`）中展开，不再增加额外主导航列。窄屏将其移到正文上方，让表格与编辑器使用完整宽度。
- [SHOULD] 概览将时间范围放在标题旁，可切换的指标横列于折线图上方；选中指标有底线，数值列靠右对齐。明细紧接图表，不重复整组指标。
- [SHOULD] 密集列表先显示标题与操作，再放视图、紧凑筛选和 `DataTable` / `ResourceTable` 表格；优先让首条记录可见。需要原位检视或快速编辑的列表使用 `ContextDrawer`（宽屏并排、窄屏抽屉覆盖）。
- [SHOULD] 主从编辑工作区（如客户端模型工作区）使用 CSS 容器查询（`@container`）按实际可用工作区宽度自适应：宽容器并列显示选择区和编辑区；窄容器保留列表/详情切换，
  不将完整列表堆在编辑器上方，也不把两栏压缩到无法操作。
- [SHOULD] 登录类短表单复用 `AuthLayout`：品牌在页首，窄表单居中，主操作与字段同宽，不附加工作区导航。
- [MUST] 加载占位与真实结构几何对齐：`SessionGate` 骨架复用 `ConsoleLayout` 桌面轨道、主舞台内边距与移动端顶栏/底栏几何；`AuthLayout` 路由等待保持 `Frame` 卡片槽位与居中高度；`RouteFallback` 对齐 `PageHeader` 与主体区块轮廓。
- [SHOULD] 页面骨架保留稳定尺寸：`PageHeader` 保留已知标题与操作槽；`ResourceTable` 等待与分页切换时保留表框、表头与页脚槽位；图表（如 `UsageTrend`）在加载或空态时预留标题、图例与绘图区高度；详情页与筛选弹层（如 `AdminDetailShell`、`RemoteEntityCombobox`）为状态切换预留稳定区域，避免延迟指示出现前后发生高度跳变。加载时序与预取交互见[首次打开与导航加载](../../../docs/development/console-interaction-standard.md#首次打开与导航加载)。
- [MUST] 当前页面不新增拖拽或缩放把手；普通布局继续使用现有 flex/grid。

## 4. 视觉规则

### 字体与间距

- [MUST] 使用 `src/index.css` 的 Geist 字体入口和 Nova 控件，不为单个页面引入另一套字体。
- [SHOULD] 页面标题复用 `PageHeader`；嵌入式标题使用 `embedded` 变体。页面内一级区块 `<h2>` 统一 `text-lg font-semibold tracking-tight`，卡片或紧凑子区块 `<h3>` 使用 `text-sm font-semibold`。概览可放大主标题与指标值，单位和比较基准仍用次级字号。
- [SHOULD] 正文、辅助说明和紧凑元数据分别复用组件的 `text-sm`、
  `text-sm text-muted-foreground`、`text-xs`，不使用 `text-[10px]` / `text-[11px]` 等任意字号，不缩小主要信息以适应列宽。
- [SHOULD] 页面根容器默认垂直间距统一为 `gap-6`（工具栏与表格可局部 `gap-3` 分组）；表单与操作组使用既有 `gap-*` 和换行布局，不同页面不另设间距比例。
- [SHOULD] 容器与圆角边界：`Frame` / `FramePanel` 用于同组 KPI、图表与认证面板；`Card`（`default` 变体）用于独立功能模块与表单卡片；`Card variant="section"` 用于页签内部、嵌入式编辑器或单页多区块平铺分隔，不包裹裸表格或无意义嵌套卡片。圆角统一复用 `--radius-*` 标准 token（如 `rounded-xs`、`rounded-md`、`rounded-xl`），不使用任意像素圆角。

### 颜色与表面

- [MUST] Console 的基础色取自 [ReUI Shared KPI Panels](https://reui.io/blocks/application/card/card-28) **Base / Nova / Neutral** 默认预览的明、暗主题。`src/index.css` 保存其同名语义变量，并通过原生 `color-scheme: light` / `color-scheme: dark` 同步滚动条、表单控件与系统主题；数值以该文件为准。其他 Block 的局部示例色不替代全局 `primary`。

| 用途 | 色彩来源与应用 |
| --- | --- |
| 画布、侧栏与控件 | 使用预览的 `background`、`sidebar`、`primary`、`accent`、`ring` 与相应前景色。亮色模式保留浅侧栏；当前页用 `sidebar-accent` 和字重，焦点另用 `sidebar-ring`。 |
| 指标与图表容器 | 按 Shared KPI Panels：Frame 为 `muted` 的 50% 透明度、面板为 `card`、边线为 `border`，值与标签分别用 `foreground` 和 `muted-foreground`。切换指标仅移动 `primary` 底线，不改变面板色。 |
| 快捷入口 | 按 [ReUI Topic Shortcuts](https://reui.io/blocks/application/card/card-41) 的 **靛蓝、橙、天蓝 600** 实色图标底与白色线条；其余入口用中性 `primary`。色块限于图标，不铺满卡片。 |
| 状态与通知 | 按 [ReUI Badge](https://reui.io/docs/badge) 与[语义色定义](https://reui.io/docs/styling)使用紫色 `info`、黄色 `warning`、红色 `destructive`。成功态是非绿色例外，用 ReUI `secondary` 中性底与前景，保留状态文字或勾号。用量变化不是健康状态，只显示有符号的数值和方向。 |
| 多序列统计 | 沿用 [shadcn-admin 的明暗图表色](https://github.com/satnaing/shadcn-admin/blob/e16c87f213a5ba5e45964e9b67c792105ec74d26/src/styles/theme.css)：依次取上游 `chart-1`、`chart-3`、`chart-4`、`chart-5`，跳过含绿色的第二组；第五序列沿用其[单序列图的 primary](https://github.com/satnaing/shadcn-admin/blob/e16c87f213a5ba5e45964e9b67c792105ec74d26/src/features/dashboard/components/overview.tsx)。图例、曲线和明细引用同一序列色，不用状态色拼盘。 |
| 资源表格 | 按 [shadcn-admin Tasks Table](https://github.com/satnaing/shadcn-admin/blob/e16c87f213a5ba5e45964e9b67c792105ec74d26/src/features/tasks/components/tasks-table.tsx)使用整体细边框、无独立色带的表头，悬停和选中分别用 `muted/50` 与 `muted`。分页与筛选在表框外。 |

- [MUST] 以上角色在明暗主题、菜单和 toast 中一致；页面不得另定义品牌色或按指标混色。

### 图标与数据

- [MUST] 操作、状态和导航图标统一来自 `lucide-react`。按钮图标使用
  `data-icon="inline-start"` 或 `data-icon="inline-end"`，尺寸由按钮负责。
- [SHOULD] 保留项目自有 `GatewayMark` 品牌图形；品牌资产不是操作图标，不以 Lucide 替换商标。
- [SHOULD] 图表沿用 `ChartContainer` 与 `--chart-*`；同一序列在图例、图线与明细中使用同色。坐标轴写清单位，选中时段能读到时间与数值，不要求读者仅靠颜色或悬停推算。
- [MUST] 控件保留可见焦点、可访问名称以及 disabled/error 状态；不只依赖颜色表达失败。

### 列宽与长内容

- [MUST] 表框宽度由工作区决定。可选数据列按内容用途分配相对宽度；显隐列只重新分配框内空间。打开详情面板后按列表剩余宽度排版，保留用户选定的字段。
- [MUST] 末尾操作列只预留按钮所需的宽度，表头与单元格固定在滚动容器右侧并使用不透明底色。描述事件类型的「操作」是数据，不固定。只有所选字段无法同时清晰展示时，才让表格内部横向滚动。
- [MUST] 在 Flex/Grid 的字段或列上允许收缩。单行输入保留框内原生滚动与光标；多行输入和只读长标识符在可用宽度内换行。选择框中的长名称可截短，但下拉选项或详情要能读全；按钮、下拉箭头和焦点环不应被挤出或裁切。

### 动画

- [MUST] 项目编写的加载、展开及后续编排动画使用 `motion/react`，不再使用
  `tw-animate-css` 或另一个动画库。
- [SHOULD] 复用 `AppProviders` 的 Motion 配置：默认短过渡，不给页面添加装饰性入场动画。
- [MUST] 响应 `prefers-reduced-motion`：Spinner 停止旋转，Skeleton 停止脉动，
  内容和加载语义保持可见；变换动画不阻碍操作。
- [SHOULD] 保留 Nova/Base UI 自带的控件、弹层状态过渡以及第三方组件内部动画；
  减弱动态效果时通过全局 CSS 关闭这些过渡，不为此重写其焦点和卸载生命周期。

## 5. 可用原语

| 角色 | 实现名称 | 源码位置（相对 `web/console/`） |
| --- | --- | --- |
| 语义颜色、圆角与主题配色 | `--background`、`--foreground`、`--radius`、`color-scheme`（`light` / `dark`） | `src/index.css` |
| 页面与内嵌区标题 | `PageHeader`、`embedded` 变体 | `src/components/shared/page-header.tsx` |
| 页面容器、双作用域可折叠轨与断点 | `ConsoleLayout`（双作用域可折叠侧栏轨）、`AuthLayout`、`useIsMobile`、`@container` 工作区容器查询 | `src/app/layouts/`、`src/hooks/use-mobile.ts` |
| 操作与状态 | `Button`、`Badge`、`StatusBadge`、`Alert` | `src/components/ui/`、`src/components/shared/status-badge.tsx` |
| 同组面板与卡片 | `Card`（`default` / `section`）、coss ui `Frame`、`FramePanel` | `src/components/ui/card.tsx`、`src/components/ui/frame.tsx` |
| 侧栏检视与快速编辑抽屉 | `ContextDrawer`（宽屏并排 / 窄屏抽屉） | `src/components/shared/context-drawer.tsx` |
| 加载、空态与异步 | `Spinner`、`Skeleton`、`EmptyState`、`AsyncResource`（含 `onRetry`） | `src/components/ui/`、`src/components/shared/` |
| 表单与搜索输入 | `Field`、`FieldError`、`InputGroup`、`InputGroupInput` | `src/components/ui/` |
| 确认弹窗 | `ConfirmDialog` | `src/components/shared/confirm-dialog.tsx` |
| 数据展示与表格 | `DataTable`、`ResourceTable`、`Table`、`ChartContainer`、`JsonViewer` | `src/components/shared/data-table.tsx`、`src/components/shared/`、`src/components/ui/` |

- [MUST] 页面复用上表和 `components/ui/` 已导出的组件，不凭名称猜测不存在的原语，不绕过 `StatusBadge`、`EmptyState`、`FieldError`、`ConfirmDialog`、`InputGroup`、`Spinner` 手写等价 DOM。
- [SHOULD] 页面组合可使用 Tailwind 工具类，无额外 CSS 类名前缀限制；
  仅调整布局和间距，不通过覆盖内部选择器改变原语语义。

## 6. 文案与数字格式

- [SHOULD] 标题说明对象，按钮说明动作，错误信息说明用户可以采取的下一步。
- [MUST] 表单编辑框、复制原值、计算、排序、请求提交与原始 JSON 保留原始精确值，不使用展示格式。
- [SHOULD] 资源以名称、设备、模型调用名或其他可辨识内容为主标签；内部 ID 仅用于消歧、复制或排障，放在需要它的详情中。
- [SHOULD] 标题下默认不加副文案；只在范围、单位、权限或操作后果会影响决策时添加说明，放在相关内容旁；
  不默认追加方法论、脚注或页面底部总结，不重复标签已经表达的内容。

### 数值与度量展示

- [MUST] 所有只读数值统一通过 `web/console/src/lib/formatters.ts` 按当前 Console 语言（`currentLocale()`）格式化，不在页面或组件中各自调用 `.toFixed()`、无参数 `.toLocaleString()` 或内联 `Intl.NumberFormat`。
- [MUST] 所有十进制展示数值按对应类别的小数位上限四舍五入，并去掉末尾多余的 `0`（如 `24.50000` 显示为 `24.5`，`1.00` 显示为 `1`，`-0.00000` 显示为 `0`）。
- [MUST] 缺失或无效值（`null`、`undefined`、空字符串、非有限数）统一显示为 `—`，与实际的零区分。
- [SHOULD] 表格数值列、KPI 读数、统计摘要、配额与费用对比等可比较数值统一使用 `tabular-nums`；纯数值表格列优先右对齐（`text-right`）。标识符和原始 JSON 使用等宽字体；普通说明不伪装成代码标签。

| 类别 | 小数位上限与舍入 | 极小非零值 / 零 | 单位与符号 |
| --- | --- | --- | --- |
| 金额 / 余额 / 额度 / 费率单价 | 按语言分组，最多 5 位小数，去尾随零；保留后端 Decimal 字符串精度 | 真实零为 `0 USD`（纯数值 `0`）；绝对值 `< 0.00001` 显示 `<0.00001 USD`（负值 `>-0.00001 USD`） | 默认带 `USD`；列头或坐标轴已标明币种时用纯数值 |
| 倍率 / 系数 / 通用小数 | 按语言分组，最多 4 位小数，去尾随零 | 真实零为 `0`；绝对值 `< 0.0001` 显示 `<0.0001`（负值 `>-0.0001`） | 纯数值或按上下文加 `×` |
| Token（摘要、图表、列表） | 十进制千进位（`< 1,000` 不加后缀，其余用 `K` / `M` / `B`），最多 2 位小数，去尾随零；舍入达 `1,000` 时进位 | 真实零为 `0` | 中英文共用 `K`、`M`、`B` |
| 精确 Token（提示、核对、阈值） | 按语言分组的精确整数，无小数位 | 真实零为 `0` | 无或按上下文标明 `tokens` |
| 输出速率（TPS） | 沿用紧凑 Token 缩放规则（最多 2 位小数，去尾随零） | 真实零为 `0 tok/s` | 附 `tok/s` |
| 整数计数（请求数、数量等） | 按语言分组整数，无小数位；概览主读数与坐标轴可用紧凑记数（最多 2 位小数） | 真实零为 `0` | 无或按上下文标明 |
| 速率均值 / 负载（RPM、Load） | 按语言分组，最多 2 位小数，去尾随零 | 真实零为 `0` | 按上下文标明 |
| 百分比与比率（成功率、缓存率、配额、环比） | 按语言格式化，最多 1 位小数，去尾随零；环比使用显式正负号 | 真实零为 `0%`；极小非零占比（`< 0.1%`）显示 `<0.1%` | 附 `%` |
| 耗时（毫秒 / 秒） | `< 1,000 ms` 显示整数或最多 2 位小数；`>= 1,000 ms` 转为秒，按语言分组最多 2 位小数，去尾随零 | 真实零为 `0 ms` | `ms` / `s`；运行时长按 `s`、`m s`、`h m`、`d h` 分级 |
| 字节容量 | 二进制 `1,024` 进位（`B` / `KiB` / `MiB` / `GiB` / `TiB`），`B` 级或 `>= 100` 取整，其余最多 1 位小数，去尾随零 | 真实零为 `0 B` | 附二进制单位 |

## 7. 避免的模式

- [SHOULD] 不把所有管理页面改成居中 hero 和卡片网格。
- [SHOULD] 不为普通元数据添加胶囊标签，不嵌套无意义的卡片。
- [MUST] 不通过隐藏页面横向溢出掩盖布局问题，不缩小正文来容纳宽表格。

## 8. 实现与集成

- [MUST] 主题值与字体入口集中在 [`web/console/src/index.css`](../../../web/console/src/index.css)。
  组件 base/style/icon 来源为 [`components.json`](../../../web/console/components.json)。
- [SHOULD] 主题选择复用 `src/app/theme.tsx` 的 `useTheme`；视觉组件来自
  `src/components/ui/` 和 `src/components/shared/`。
- [SHOULD] 状态归属、依赖版本和验证流程查阅
  [Console 开发指南](../../../docs/development/console-ui.md)，不在视觉规范重复应用架构。

## 术语

| 名称 | 含义 |
| --- | --- |
| Nova | 本项目采用的 shadcn `base-nova` 控件视觉基线 |
| CSS token | `src/index.css` 中可在明暗主题间替换的语义变量 |
| Motion | 项目动画使用的 `motion/react` 入口 |
