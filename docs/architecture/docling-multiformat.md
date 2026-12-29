# 可选 Docling 多格式解析

上传和重新解析对话框提供默认关闭的 Docling 开关。适用 PDF、DOCX、PPTX、XLSX、HTML/HTM、MD/Markdown、CSV；混合批次中其他格式沿用原解析器。当前运行的隔离环境为 Docling 2.65，使用本机已安装版本确认支持范围，未升级框架。

前端提交 `parser_engine_overrides.docling_layout=true`；Go 白名单保留设置，并对适用扩展名指定 builtin 入口；Python Parser facade 在文件容器校验后接入 Docling，普通及流式 gRPC 请求均支持。保留 `pdf_docling_layout` 旧设置兼容。强制扫描 PDF 与此选项互斥。没有配置隔离环境或转换失败时明确报错，不静默换解析器。

PDF 继续现有版面、源坐标、页脚保留和页码排除逻辑。其他格式使用各自 Docling 原生后端导出结构化 Markdown，经过现有 manifest、切片、入库和检索流程。没有验证的页码/坐标不会伪造，引用可按实际文字匹配。当前非 PDF 路径提取文字和表格，不提取内嵌媒体，界面已说明。该路径为可选对照能力，不承诺优于已有解析器。

验证包括格式路由的普通/流式请求、关闭默认、不支持格式、Office 容器校验、旧 PDF 开关回归及实际六格式转换。真实 DOCX、XLSX、HTML、Markdown 取自既有法律样本；PPTX、CSV 是功能连通性小样，不计入真实法律质量验收。未更改模型、切片配置或并发上限。

实测六格式均转换成功：DOCX 2157 字符、PPTX 36、XLSX 17846、HTML 8370、Markdown 8024、CSV 79。Python 解析开关/路由/manifest 回归 34 项及 36 个子测试通过。此为流程连通性验证，尚非各格式检索质量优劣结论。
