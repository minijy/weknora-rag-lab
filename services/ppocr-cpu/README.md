# 本地 CPU PP-OCR 服务

使用 PP-OCRv5 mobile 的 ONNX 权重，通过 RapidOCR 3.10.1 / ONNX Runtime 运行。只使用 CPU，默认 2 个线程、单个推理任务；仅监听 `127.0.0.1:18458`。适合 Intel Mac 无 GPU 本地使用，也可在有对应依赖轮子的 Linux/其他 macOS 环境部署。不是 PaddlePaddle 官方 Serving 进程。

## 安装

使用 Python 3.12 创建独立环境，运行目录不要放进 Git：

```sh
python3.12 -m venv /path/to/ppocr-runtime/env
/path/to/ppocr-runtime/env/bin/python -m pip install --only-binary=:all: -r services/ppocr-cpu/requirements.txt
/path/to/ppocr-runtime/env/bin/python services/ppocr-cpu/prepare_models.py --model-dir /path/to/ppocr-runtime/models
```

`models.lock.json` 固定三个 ONNX 文件的下载地址和 SHA-256。模型从 RapidAI/RapidOCR 的版本化导出获取；启动会检查文件完整性，缺失或损坏时停止，不自动换模型。安装完依赖、准备好权重后可以断网运行。模型许可证与归属参见仓库 `licenses/rapidocr-MODEL_LICENSES.md`，上游说明：

- https://rapidai.github.io/RapidOCRDocs/v3.10.0/en/install_usage/rapidocr/how_to_use_ppocrv5/
- https://github.com/RapidAI/RapidOCR/blob/main/python/MODEL_LICENSES.md

## 启动

```sh
PPOCR_PYTHON=/path/to/ppocr-runtime/env/bin/python \
PPOCR_MODEL_DIR=/path/to/ppocr-runtime/models \
services/ppocr-cpu/start.sh
```

可以设置 `PPOCR_PORT`（默认18458）和 `PPOCR_THREADS`（默认2）。服务是前台进程，可由你自己的进程管理器托管；脚本不会擅自安装系统后台服务。健康检查 `GET http://127.0.0.1:18458/health`。

本服务没有外部鉴权，固定仅绑定回环地址。不要直接改成公网监听；容器或远程部署需要有鉴权的入口及应用出站网络配置。

## WeKnora 接入

设置 → 模型配置 → OCR：

- 名称：`PP-OCRv5-mobile-CPU`
- 服务商：PP-OCR (PaddleOCR)
- Base URL：`http://127.0.0.1:18458/ocr`（完整路径）
- API Key：本机服务留空
- 超时：120 秒
- 模型并发：1（默认）

上传 → 图像处理 → 已配置的 OCR 服务 → 选择该模型。仅做 OCR 时，选择手动方案，关闭图片描述，保留文字识别，不需视觉大模型。

**一般 Word/PDF 的正常正文直接提取；本服务只接收解析器提取出的图片。只有真正的扫描 PDF 或特意做扫描测试时，才开启“按扫描件解析 PDF”。** 不应为了启用 PP-OCR 而默认把所有文本 PDF 变成图片。

Docling PDF 路径也提取原生内嵌图片并进入本流程。Excel、Docling Office 和网页尚未提取出来的内嵌图片，不会因启动本服务自动补齐。此服务也不负责将双栏、表格恢复成文档结构。

## HTTP 协议

`POST /ocr`，Content-Type 为 application/json：

```json
{"file":"<图片原始字节的 Base64>","fileType":1,"visualize":false}
```

返回 PaddleOCR 通用 OCR 兼容信封：

```json
{"errorCode":0,"result":{"ocrResults":[{"prunedResult":{"rec_texts":["文字"],"rec_scores":[0.99],"dt_polys":[]}}]},"elapsed_seconds":0.8}
```

不接受 URL、不拉取外部文档，不接受 PDF 字节；PDF 页渲染由 WeKnora 做。最大图片32MiB、2400万像素，JSON44MiB。单推理任务与最多4个连接，忙碌返回429/503，WeKnora后台通过模型并发治理排队。正在执行的 ONNX 调用不能中途抢占；删除任务能取消等待与后续请求，已开始的单页 CPU 推理可能需要自然结束。

服务日志不保存文档文字、图片或请求体。只记录启动和错误类型。识别原文及边界保存在调用端既有文档流程中。

## 检查与评测

```sh
/path/to/ppocr-runtime/env/bin/python -m unittest discover -s services/ppocr-cpu -p 'test_*.py' -v
```

可选评测依赖见 `requirements-eval.txt`，`benchmark.py` 读取已冻结的页面 PNG 和原件信息，输出逐页文本、响应、耗时及文本层对照误差：

```sh
/path/to/ppocr-runtime/env/bin/python services/ppocr-cpu/benchmark.py \
  --manifest /path/to/samples.freeze.json --output /path/to/results
```

原件、测试输出、模型权重和环境不提交进仓库。服务源码、固定依赖、权重校验清单和部署说明提交。
