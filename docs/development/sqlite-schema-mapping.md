# SQLite 列编码与数据库约束

> 状态：当前。

[SQLite 有序迁移链](../../migrations/sqlite/0001_baseline.sql)（`migrations/sqlite/` 下的全部前向迁移脚本）定义业务表、索引、触发器与初始数据。`STRICT` 表和连接上注册的校验函数共同约束写入；[生命周期](sqlite-lifecycle.md)说明迁移链、文件身份和重开条件。

## 列编码

| 值 | SQLite 表示 |
| --- | --- |
| UUID | 规范小写、带连字符的 TEXT |
| 枚举、布尔、计数 | 枚举为 TEXT + CHECK；布尔和计数为有取值范围的 INTEGER |
| 时间戳、日期 | UTC 六位微秒加 `Z`，或 `YYYY-MM-DD`；微秒量化与 PostgreSQL 端一致 |
| 二进制与 JSON | 哈希等二进制字段为 BLOB；JSON 对象与数组按列校验类型、元素和 NULL 约束 |
| 金额 | 规范十进制 TEXT；费用 对应 numeric(24,8)，单价 对应 numeric(24,12)，输出速率 对应 numeric(14,4) |

列适配器检查精度和范围，计费逻辑决定舍入。余额更新和费用汇总使用精确有理数，见[金额精度与查询](sqlite-metering.md)。

## 写入与查询

- 更新受事务时钟保护的行时设置 `updated_at=ag_now()`。备份与直接 SQL 检查也要使用注册了 schema 函数的连接。
- 终态事实记录请求所用的凭证归属，事实与结算回执不可更新或删除。查询日志可独立删除。已成功结算的 UUID 再次交付不会产生新的待结算项。
- 操作规则、tier 和候选通过外键、唯一性及操作约束关联；控制面在提交前编译整个路由图。标记删除的模型和渠道不再接受新引用。
直接 SQL 约束与重开验证见[真实文件测试](../../internal/store/sqlite_linux_test.go)。双后端共用[黑盒对照](../../e2e/go_parity/)。
