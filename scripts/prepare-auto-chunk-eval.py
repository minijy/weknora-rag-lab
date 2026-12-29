"""Combine existing immutable DocReader output with two parsed office documents."""
import argparse
from pathlib import Path
import re
import shutil


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--multisource", type=Path, required=True)
    cli.add_argument("--out", type=Path, required=True)
    args = cli.parse_args()
    root = Path(__file__).resolve().parent.parent
    parsed = root / "testdata/legal_complex/output"
    corpus = args.out / "corpus"
    shutil.copytree(args.multisource / "corpus", corpus, dirs_exist_ok=True)
    shutil.copyfile(parsed / "01_法院破产重整文书格式.md", corpus / "docx.md")
    slides = (parsed / "03_健康人生绿色无毒_司法局课件.md").read_text(encoding="utf-8")
    slide9 = re.search(r"^<!-- Slide number: 9 -->", slides, re.MULTILINE)
    if not slide9:
        raise ValueError("Expected slide 9 boundary in the saved DocReader output")
    (corpus / "slides.md").write_text(slides[:slide9.start()], encoding="utf-8")
    extra = root / "testdata/auto_chunk_eval/gold-extra.jsonl"
    gold = (args.multisource / "gold.jsonl").read_text(encoding="utf-8")
    (args.out / "gold.jsonl").write_text(gold.rstrip("\n") + "\n" + extra.read_text(encoding="utf-8"),
                                        encoding="utf-8")


if __name__ == "__main__":
    main()
