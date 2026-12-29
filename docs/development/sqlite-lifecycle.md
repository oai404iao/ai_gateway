# SQLite 文件与迁移生命周期

> 状态：当前。服务、管理员命令和停机备份恢复共享文件所有权检查。

## 信任边界

[Go 驱动入口](../../internal/store/sqlite_linux.go)只接受 Linux 上的本地绝对路径，如 `sqlite:///var/lib/ai-gateway/sqlite/gateway.sqlite`。拒绝查询参数、路径别名和内存库。支持 ext、XFS、Btrfs、overlay 与测试用 tmpfs。不要把持久账本放在 tmpfs 上。

目录必须归运行用户所有，权限为 `0700`。数据库、身份文件及已有的 WAL、SHM 和 journal 文件必须是该用户所有的单链接普通文件，权限为 `0600`。禁止运行期间替换、删除或复制数据库。文件锁不防御同 UID 恶意进程或 root。

## 两层所有权

`sqliteOwner.acquire` 依次独占锁定目录和数据库文件。启动第二个服务或并发运行管理员 CLI 会争用相同锁。关闭数据库时释放文件描述符。建立及重用连接时检查原始文件身份和 `.identity` 内容，拒绝路径替换。

驱动由 `github.com/ncruces/go-sqlite3` 和内嵌的 SQLite WASM 提供。版本以 [go.mod](../../go.mod) 为准，宿主机上的 `sqlite3 --version` 不是应用所用版本的证明。每条连接注册[列校验和时钟函数](../../internal/store/functions_linux.go)。

## 数据库身份与非破坏性拒绝

只有新空库且没有遗留侧文件时才生成身份 UUID。`<数据库路径>.identity` 与 `_gateway_sqlite_identity` 必须匹配。发现不一致时停止操作，核对备份，不要重建标记来绕过拒绝。

已有库在建立 SQLite 连接前先核对文件头中的应用标识和身份版本。若有 WAL，打开时保留它，直到历史检查通过。备份、恢复和校验还要求已应用迁移数与本程序完全匹配。旧 SQLite 库只用原版本恢复，没有跨基线转换步骤。

## 原子 migration runner

`installSQLite` 在连接上临时关闭外键，开启立即事务，核对 `application_id`、`user_version`、身份表结构和迁移历史。[迁移器](../../internal/store/store.go) 按版本及校验和验证前缀，再顺序执行[待应用脚本](../../migrations/sqlite/)。提交前执行外键检查。提交后启用 WAL、恢复外键并检查 `synchronous=FULL`、`trusted_schema=OFF` 和递归触发器。提交结果不明时先重开核对，不假定事务已回滚。

## 验证

```sh
go test -count=1 ./internal/store
```

[离线备份恢复](../user/sqlite.md)必须使用新目录。任一步失败都不要启动半套恢复结果。进程强杀不能模拟任意设备断电。

## 外部依据

2026-09-18 核对：

- [SQLite 文件损坏边界](https://www.sqlite.org/howtocorrupt.html)：POSIX 锁、额外文件描述符、
  路径修改和运行中复制的风险，不可由简单 sidecar lock 自动消除。
- [SQLite WAL 只读边界](https://www.sqlite.org/wal.html#read_only_databases)：
  主文件只读不等于整个侧文件集合不会变化。
- [SQLite 延迟外键](https://www.sqlite.org/foreignkeys.html#fk_deferred)：
  约束可在 COMMIT 时失败，runner 必须覆盖这个失败点。
