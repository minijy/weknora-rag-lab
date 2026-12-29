"""LlamaIndex semantic node parsing with local evaluation embeddings."""
import re

from llama_index.core import Document
from llama_index.core.embeddings import BaseEmbedding
from llama_index.core.node_parser import SemanticSplitterNodeParser
from pydantic import PrivateAttr

from legal_chunk_quality import has_table_records, structural_split


_SENTENCES = re.compile(r"[^。！？；\n]{0,119}[。！？；\n]|[^。！？；\n]{1,120}")


class LocalEvaluationEmbedding(BaseEmbedding):
    _client = PrivateAttr()

    def __init__(self, client):
        super().__init__(model_name=client.model, embed_batch_size=16)
        self._client = client

    def _get_query_embedding(self, query):
        return self._client.encode([query], "query")[0].tolist()

    async def _aget_query_embedding(self, query):
        return self._get_query_embedding(query)

    def _get_text_embedding(self, text):
        return self._get_text_embeddings([text])[0]

    def _get_text_embeddings(self, texts):
        return self._client.encode(texts, "passage").tolist()


def _sentence_units(text):
    return _SENTENCES.findall(text)


class LlamaIndexChunker:
    def __init__(self, client, percentile):
        self.parser = SemanticSplitterNodeParser.from_defaults(
            embed_model=LocalEvaluationEmbedding(client),
            sentence_splitter=_sentence_units,
            buffer_size=1,
            breakpoint_percentile_threshold=percentile,
            include_metadata=False,
            include_prev_next_rel=False,
        )

    def split(self, text, strategy, size, overlap):
        if strategy == "llamaindex-legal" and has_table_records(text):
            return structural_split(text, size, overlap), "structure-table"
        nodes = self.parser.get_nodes_from_documents([Document(text=text)])
        offset = 0
        chunks = []
        for node in nodes:
            body = node.text
            end = offset + len(body)
            if not body or text[offset:end] != body:
                raise ValueError(f"LlamaIndex changed the source at character offset {offset}")
            if strategy != "llamaindex-raw" and len(body) > size:
                for part in structural_split(body, size, overlap):
                    chunks.append({**part, "start": part["start"] + offset, "end": part["end"] + offset})
            elif body.strip():
                chunks.append({"start": offset, "end": end, "text": body, "embedding_text": body.strip()})
            offset = end
        if offset != len(text):
            raise ValueError(f"LlamaIndex covered only {offset} of {len(text)} characters")
        return chunks, "llamaindex-semantic" if strategy == "llamaindex-raw" else "llamaindex-semantic-capped"
