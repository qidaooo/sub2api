# seoul-ci

这个分支只放首尔定制版的发布流水线（`.github/workflows/seoul-release.yml`）。

- `seoul/patches`：基于某个官方正式版 tag 的自定义补丁（Codex 中断、账户评估）。
- 流水线每 4 小时检查一次官方最新正式版，把补丁临时叠上去，跑后端单元测试和前端构建，再编译 linux/amd64 并发布 `seoul-v<官方版本>-seoul.<补丁commit>` release。
- relay2 上的 `sub2api-autoupdate.timer` 每小时拉一次最新的 `seoul-v*` release，等空闲时切换，健康检查失败自动回滚。
- 补丁冲突时流水线失败（GitHub 发邮件），线上保持旧版本。手工把 `seoul/patches` 改基到新 tag、解决冲突后推送，再手动运行一次流水线即可。
