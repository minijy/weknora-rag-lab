# 独立 OCR 模型与上传流程

## 页面操作

1. 在 **设置 → 模型配置 → 添加模型** 中选择独立的 **OCR** 类型。
2. 来源为 HTTP API（服务可以部署在本机、内网或远端，不走 Ollama 拉取）。
3. 服务商选择 **PP-OCR (PaddleOCR)** 或 **Compatible HTTP OCR**。
4. 填写名称、展示名称、**完整接口地址**、可选 API Key 和超时。名称用于管理；当前两个协议不会把名称当聊天模型参数发送。
5. 点击“测试连接”，成功后保存。也可保存后在“模型测试”中上传一张真实图片查看输出。
6. 上传文档 → 图像处理 → 开启 → **OCR 文字识别方式：已配置的 OCR 服务**，选择刚才保存的服务。知识库编辑页也支持相同默认配置。

新建、编辑、复制、密钥管理、模型列表和测试复用现有模型管理机制；OCR 独立分组，不再冒充“视觉大模型”。

## OCR 与图片理解的边界

OCR 只读取图片中可见的文字。图片描述和智能方案的图片属性观察仍由视觉模型完成。

**仅需 OCR 时，可以不配置视觉模型：选择已保存的 OCR 服务，使用手动方案，明确关闭图片描述并保留 OCR。** 如果启用描述或智能观察，则页面和后台都要求视觉模型，避免后台空模型调用。

默认仍为视觉大模型 OCR。旧任务和知识库未设置新增字段时保持原路径；独立 OCR 失败时不会偷偷退回大模型。

## 保存的数据

OCR 模型仍保存在租户所属 `models` 表中，不需要新建 OCR 配置表：

```json
{
  "name": "PP-OCR",
  "display_name": "本地中文英文 OCR",
  "type": "OCR",
  "source": "remote",
  "parameters": {
    "provider": "paddleocr",
    "base_url": "http://ocr-server:8080/ocr",
    "api_key": "<仅在提交或凭据管理中提供>",
    "extra_config": {"timeout_seconds":"120"}
  }
}
```

API Key 沿用现有存储加密、读取解密、列表脱敏及独立凭据接口。模型配置页不会在列表响应中拿到明文 Key。

知识库和本次上传的 `process_overrides.vlm_config` 只保存引用：

```json
{
  "enabled": true,
  "model_id": "<可选：图片描述用的视觉模型 ID>",
  "ocr_provider": "model",
  "ocr_model_id": "<已保存的 OCR 模型 ID>"
}
```

OCR 模型 ID 与视觉模型 ID 独立。上传界面不携带 OCR 服务地址、密钥。没有数据库结构迁移：新增字段保存在现有 JSON 配置中。

## 后台流转

```text
HTTP 上传 / 重新解析
 → 保存本次配置快照（ocr_model_id）
 → 原有解析器提取正文及图片，或扫描 PDF 生成页图片
 → 按知识库所属租户解析 OCR 模型 ID
 → 校验类型、协议、地址和超时
 → 读取模型凭据
 → 调用指定 OCR 服务
 → 沿用原有 OCR 输出校验
 → 保存 image_ocr 切片、关联图片及来源
 → 沿用原有索引与引用流程
```

模型读取通过现有 `ModelService.GetModelByID`，只查当前执行租户，检查模型是否存在、是否可用；不跨租户借用凭据，不在失败后选择别的 OCR 服务。过程记录包含 `ocr.provider` 和 `ocr.model_id`；纯 OCR 路径的 `vlm_model_id` 记为 `not_used`。

知识库引用该模型时，现有模型删除检查会返回 `ocr_model` 引用，要求先解除绑定。仅某次上传覆盖引用、没有知识库绑定的历史任务，沿用现有模型生命周期规则；如果执行前模型已删除，会明确失败。

## 接口协议

### PP-OCR / PaddleOCR 通用 OCR

填写完整地址，例如 `http://ocr-server:8080/ocr`。适配 PaddleOCR 通用 OCR 服务，**不是** PaddleOCR-VL 聊天 API，也不是 PP-Structure 的 `/layout-parsing`。

请求：

```json
{"file":"<图片字节的 Base64>","fileType":1,"visualize":false}
```

响应：

```json
{"errorCode":0,"result":{"ocrResults":[{"prunedResult":{"rec_texts":["第一行","第二行"]}}]}}
```

按服务返回顺序连接文字行；不臆造表格、位置或置信度。`rec_texts: []` 是有效无文字；缺失字段、非零错误码或错误 JSON 都作为失败记录。

协议参考：[PaddleOCR 通用 OCR 官方服务文档](https://www.paddleocr.ai/main/en/version3.x/pipeline_usage/OCR.html)。

### 其他兼容 HTTP OCR

请求：`POST` 到完整配置地址，JSON：

```json
{"image":"<图片字节的 Base64>"}
```

响应：

```json
{"text":"识别出的原文\n下一行"}
```

无文字时返回 `{"text":""}`。其他厂商格式需要在服务侧或适配服务中转成这个协议，并非任意 OCR URL 都能直接兼容。

## 连接测试和限制

- 编辑页的连接测试使用固定的合成 `OCR 123` 图片；检查鉴权、可达性、返回协议，不声称识别准确率达标。
- 保存后的模型测试支持用户上传图片，复用实际 OCR 客户端。
- API Key 非空时通过 Bearer 头发送；支持现有自定义请求头，保留头不能覆盖认证及请求体类型。
- 超时默认 120 秒，可配置 1–600 秒。任务取消会取消 HTTP 请求。
- 单图最多 32 MiB、响应最多 8 MiB；不跟随重定向，错误信息不回显响应正文或密钥。
- 地址保存及调用沿用应用网络策略，传输层也校验实际连接地址，避免 DNS 重绑定绕过检查。本机/内网服务需由管理员在现有出站网络白名单中允许。

## 兼容与部署

先前 `ocr_provider: paddleocr/http` 的全局配置路径保留兼容；新增上传主要使用 `ocr_provider: model`。原有 `config.yaml` 的 `ocr` 节点及对应环境变量仅用于旧配置，不是新页面模型的存储位置。

模型页保存配置无需改服务端 YAML、无需因新增或修改一个 OCR 服务重启应用。**本次代码功能本身需要部署新后端和前端才能生效。**

仓库内已提供可单独部署的 CPU 服务：见 [部署说明](../../services/ppocr-cpu/README.md)。模型页面只保存连接配置；服务进程及权重独立管理。

此改动只处理“图片已经提取出来以后”的 OCR。Excel、Docling Office 和网页路径未提取的内嵌图片，不会因为新增模型类型就自动进入 OCR；正常正文、单元格继续直接解析。

## 验证状态

- Go OCR 客户端、服务、HTTP handler、模型引用与租户隔离相关测试通过。
- 前端模型编辑、来源状态、引用提示、上传及图片配置相关 112 项测试通过。
- Python 服务 4 项协议、异常、并发和权重检查测试通过。
- Vite 构建通过。全量类型检查仍有未改动的 `PdfReviewWorkspace.vue:101` 旧类型错误。
- 已部署本地 CPU 服务并在当前用户租户配置独立 OCR 模型及专用验证知识库。
- 真实样本结果与未通过项见 [CPU 实测记录](ppocr-cpu-validation.md)。没有修改检索模型、切片和候选预算。
