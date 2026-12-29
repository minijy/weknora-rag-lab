# WeKnora RAG Lab

基于 [Tencent/WeKnora](https://github.com/Tencent/WeKnora) 改造的文档处理与普通 RAG 项目。主要代码为 **Go + Python**，保留 Vue 前端及必要的部署、配置和迁移文件。

这是持续验证中的个人研究版本，尚未达到生产验收门槛。保留上游 MIT 许可证及第三方声明；Go module path 仍为 `github.com/Tencent/WeKnora`，以保持内部导入兼容，并不表示本仓库由腾讯发布。

## 当前流程

```text
原件上传 → DocReader 解析 → 结构切片 → 审核与索引
用户原问题 → [可选：一次短模型分析召回偏向]
           → BGE-M3 向量检索 + BM25 关键词检索
           → RRF 融合 → BGE-v2-M3 INT8 重排
           → 去重/上下文与引用整理 → 回答模型
```

- 已撤除大模型命题切片支线，旧 `proposition` 设置只兼容映射到结构 `auto`。
- `query_bias_enabled` 默认关闭。在“搜索设置 → 结果融合（RRF）”中可开启；只分析偏向，不启用来源规划、拆问或改写。
- 该短分析独立调用的输出上限32 tokens、超时10秒；失败保留静态权重。若明确启用了原有改写功能，则共用原有一次调用。
- 仓库默认关闭问题改写和额外查询扩展；当前验收配置为30条候选。部署时仍须核对租户与助手配置，不能把默认值当作全局硬上限。
- 文档版本、审核发布、关键词正文与元数据隔离、证据上下文及引用处理的相关改动保留。

## 目录

| 路径 | 内容 |
| --- | --- |
| `cmd/`、`internal/` | Go API、入库服务、检索与问答流程 |
| `docreader/` | Python 文档解析服务 |
| `frontend/` | Vue 管理界面 |
| `config/` | 配置与示例，不含实际凭据 |
| `migrations/` | 数据库迁移 |
| `scripts/` | 工程与本地模型脚本 |
| `docs/rag-lab/` | 本仓库现状和开关说明 |

## 构建与检查

Go版本以 `go.mod` 为准；Python要求见 `docreader/pyproject.toml`。请自行配置模型服务及凭据，不要将Key写入仓库。

```bash
go build -tags sqlite_fts5 -o build/weknora ./cmd/server
go test -tags sqlite_fts5 ./internal/types ./internal/infrastructure/chunker
python3 -m compileall -q docreader scripts
```

前端在 `frontend/` 下按 `package.json` 与锁文件安装依赖和构建。文档解析依赖及安装方法见 [DocReader说明](docreader/README.md)。部署方式参考 [上游README](README.upstream.md) 和 [中文部署说明](README_CN.md)，使用本地源码构建镜像时请核对Compose中的build/image设置，避免误跑上游镜像。

本仓库不含本机数据库、文档原件、模型权重、API Key、既有问答记录或完整离线验收集。部分以环境变量显式启用的工作区回放测试需要独立数据，默认跳过；不要把缺少本机验收数据的测试理解为质量验证通过。

## 验证状态

历史冻结288题中，保留208道旧通过答案，工程修复后新增24道合格，累计记录232/288；其中23道来自34题补测，另1道中断恢复在此前完成。该数字不是当前结构切片及新偏向开关下重新生成的全量验收，也不是公开可复现基准。尚未灰度。

本次新增偏向开关完成配置、单次调用、失败回退、并行传递与真实RRF挂钩测试，以及前端42项设置测试和服务编译；未声称已证明问答质量提升。

GitHub Actions仅提供手动源码检查。上游发布流程留在 `docs/upstream-workflows/` 供参考，不自动发布镜像、包或Release。

## 许可证

见 [LICENSE](LICENSE) 和 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。原项目版权声明和第三方许可证保留。
