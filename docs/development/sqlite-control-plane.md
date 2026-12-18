# SQLite 身份与控制面

> 状态：当前。服务和管理员 CLI 共用 SQLite 文件所有权检查与迁移入口。

## 分派与范围

`cmd/gateway` 通过 `store.Open` 打开 SQLite。认证、管理员、自助服务、拓扑和设置处理器共享同一连接。各包在 SQL 边界处理数据库方言，见[持久化操作接口](persistence-interfaces.md)。

## 身份、会话与管理员

同一公共仓储覆盖：

- 活跃 Console 身份、登录和 normal/password-change 会话用途隔离；
- refresh 轮换、重放撤销、本人/其他/全部会话撤销及过期状态；
- profile、显示名/密码变更、auth-version 和会话失效；
- 临时密码、到期拒绝、不能重置自己及管理员资格；
- 邀请/重发/接受，注册码版本、次数、余额、启停和到期；
- 首个管理员 bootstrap 与现有活跃管理员密码 reset。

两个管理员 CLI 已使用与 serve 相同的配置/owner/迁移入口，
密码仍只从 stdin 读取，`internal/store` 检查目录、文件和身份标记。
密码哈希、JWT、Token 及权限策略不因后端改变。

## 完整配置变更

用户、组、Policy、Key、模型/profile/操作规则/tier/candidate、
接入/凭证/逻辑渠道/能力/管理组、代理、模板及动态设置均走现行控制面。
批量操作、目录同步、自动禁用/恢复和 reload 也不是逐行非事务入口。

完整 runtime records 在同一读事务加载，包括 Codex 状态与路由依赖。上游资源的绑定、能力和候选分别遵守[拓扑契约](upstream-identity-capabilities.md)。

权限/版本/所有权在存储检查；保留秘密脱敏、自助 Key 签发或修改目标时的 Policy 范围校验、
墓碑和不可逆撤销。能力删除自动修剪候选、空层及停用规则；
逻辑渠道与组须先解除依赖再删除。

## 事务与金额

所有操作共享一个连接。更新受时钟保护的列时使用 `updated_at=ag_now()`，不要使用 `CURRENT_TIMESTAMP`。提交之前检查身份、权限、ETag 和候选依赖。审计与业务写入同事务。提交后重新发布快照，失败时不能继续授权已撤销的 Key。

余额按[列精度](sqlite-schema-mapping.md)写入规范十进制文本，不能从审计 JSON 或浮点数还原。持有写事务时不等待供应商响应。

## 验证

```sh
go test ./internal/auth ./internal/account ./internal/invitations ./internal/adminwrite ./internal/selfservice
go test ./internal/topologywrite ./internal/network ./internal/routing ./internal/settings
```

核对并发领取最后一个邀请码、角色变化、会话撤销、越权访问、过期版本回滚和发布失败。历史测试矩阵见[旧版控制面](https://github.com/oai404iao/ai_gateway/blob/d6a69b2/docs/development/sqlite-control-plane.md)。
