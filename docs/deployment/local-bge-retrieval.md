# 本地 BGE 检索模型接入

此配置提供本地验证用 BGE-M3 稠密向量接口与 BGE-reranker-v2-m3 INT8 ONNX 重排接口。不自动修改租户默认模型、替换旧索引、切片、候选预算或问答提示词。

## 实时服务

使用已有包含 PyTorch、Transformers、NumPy、ONNX Runtime 的 Python 环境。服务只监听 127.0.0.1，不下载模型、不执行远程模型代码。

```sh
HF_HUB_OFFLINE=1 TRANSFORMERS_OFFLINE=1 python scripts/local-bge-retrieval.py \
  --port 18442 \
  --embedding /absolute/path/to/bge-m3-snapshot \
  --reranker /absolute/path/to/bge-reranker-v2-m3-int8
```

Embedding 目录须为固定版本 BGE-M3 的本地模型目录；reranker 目录须包含配套 tokenizer 与 `onnx/model_quantized.onnx`。本轮已验证模型的 SHA-256 记录在工作区 `outputs/local-bge-integration/weight-checks.json`。依赖在不同环境时，配置该 Python 的模块搜索路径，不需要重新下载权重或全局安装框架。

- `GET /health`：明确标明 live/replay 模式、1024 维、512 token 上限及请求计数。
- `POST /v1/embeddings`：OpenAI 兼容响应；请求必须包含 `model=BAAI/bge-m3`、`input` 和 `input_type=query|document`。文本不添加 E5 前缀；CLS 池化、归一化、512 token 截断。
- `POST /v1/rerank`：Cohere 兼容响应，返回原始输入位置的 `index/relevance_score`。请求模型为 `BAAI/bge-reranker-v2-m3-int8`，单次最多 30 文档，512 token，CPUExecutionProvider；返回全部分数，不在服务中叠加权重、筛选或 MMR。

两款模型均使用 `config/examples/local-bge-models.json` 对应的正式模型记录结构。Embedding 的 `spec.compat` 显式传递 query/document 角色。现有 Go 模型工厂无需新增供应商适配。

## 索引及预算

BGE-M3 为 1024 维。旧 E5 384 维索引须保留，不能混放或把旧向量直接改标签。针对同一份冻结切片创建独立 1024 维索引，或在新的验证知识库中绑定 BGE-M3 后重新编码既有切片；不要重新解析或切片来掩盖模型接入差异。

本轮固定回放：512 字符、零重叠，原有 proposition 配置及其既有回退方式；每通道 150，RRF k=60、向量 0.7/关键词 0.3，融合后 30。不要把两个通道的 150 相加当作模型候选预算；重排实际输入仍限 30。

## 无推理回放

只有需要复现已保存实验时使用：

```sh
python scripts/local-bge-retrieval.py --mode replay --port 18440 \
  --replay-root /absolute/path/to/weknora-rebuild
```

此模式读取固定的 BGE 向量与 44 组重排分数；未知文本或不同查询/文档序列返回 400，不模糊匹配，不自动转为真实推理。INT8 分数可能随原来的 padding 批次变化，因此缓存严格按原查询与整个文档序列匹配，不将重复文本对强行合成一个分数。回放请求的模型配置使用 18440，与实时配置 18442 分开。

## 验收边界

正式 Embedding/Reranker 客户端、SQLite FTS5/sqlite-vec 仓储及 RRF 已在工作区回放；结果与旧记录完全一致。每次构建 SQLite 检索程序应带 `-tags sqlite_fts5`，否则关键词通道不能通过验收，不能静默将其计作正常双路召回。

纯模型分数排序与普通问答的综合分数/MMR 是不同流程。普通问答也会先清理重排文本，可能与冻结的 EmbeddingContent 不同。因此固定候选回放通过不等于普通问答全部通过。未完成同流程回答、引用、拒答和时延验收前，不切换既有默认实例，不灰度。

## 关键词元数据缺陷及修复状态

此前已确认：只将知识库标识从 frozen-integration 改为真实 UUID，就会改变关键词排名。原 FTS5 把 source_id/chunk_id/knowledge_id/knowledge_base_id 与正文一起建词；只用 content-scoped MATCH 不能排除它们对 BM25 文档长度的影响。

现已将这四列声明为 UNINDEXED，仍保留元数据行形状、lite_embeddings 关联及过滤逻辑。启动时识别并在单个事务中重建旧 contentless/external-content FTS 索引，只从既有 lite_embeddings 正文恢复分词，不重算向量。失败时回滚旧表，并阻止新仓储实例使用失败的关键词索引或提交新索引写入；重复启动不会反复重建。

两批44题已验证：仅更换知识库ID，向量排名、关键词排名、融合前30的ID及分数完全相同。源行和向量摘要不变。

真实节点连续回放（实际HTTP召回→RRF→BGE重排→合并→过滤→上下文预算→编码证据）已完成。原模型、切片、权重、30候选以及4000token/20passages上下文限制均未修改；原配置的重排门槛0.3保留。第一批重排前5和最终上下文18/18找齐，第二批15/18。

未通过的T03、T07正确证据排第1但分数不足0.3，整题被过滤；T17中国侧排第6、低分被删，只保留英国侧；该题还存在相对排序不足，不能仅称为门槛问题。固定候选的纯模型排序18/18不等于默认门槛/综合排序/MMR的真实结果。本轮不改这些策略或prompt，不宣称完整问答通过，不灰度。详情见工作区 outputs/fts-metadata-repair/README.md。
