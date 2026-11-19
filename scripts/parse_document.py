import base64
import gzip
import importlib
import io
import json
import logging
import os
import re
import shutil
import subprocess
import sys
import tarfile
import zipfile
from bisect import bisect_left, bisect_right
from pathlib import Path, PurePosixPath

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "vendor" / "weknora"))
logging.disable(logging.CRITICAL)

PARSERS = {
    "pdf": ("pdf_parser", "PDFParser"),
    "doc": ("doc_parser", "DocParser"),
    "docx": ("docx2_parser", "Docx2Parser"),
    "xls": ("excel_parser", "ExcelParser"),
    "xlsx": ("excel_parser", "ExcelParser"),
    "ppt": ("markitdown_parser", "MarkitdownParser"),
    "pptx": ("markitdown_parser", "MarkitdownParser"),
    "html": ("html_parser", "HTMLParser"),
    "mhtml": ("mhtml_parser", "MHTMLParser"),
    "epub": ("epub_parser", "EPUBParser"),
    "xmind": ("xmind_parser", "XMindParser"),
    "md": ("markdown_parser", "MarkdownParser"),
}
IMAGES = {"jpg", "jpeg", "png", "gif", "bmp", "tiff", "tif", "webp", "avif", "heic"}
MEDIA = {"wav", "mp3", "m4a", "mp4", "m4v", "mov", "ogg", "opus", "webm", "mkv", "flac", "aac", "avi"}
TEXT = {"txt", "text", "log", "json", "csv", "tsv", "xml", "yaml", "yml", "rst", "sql", "py", "js", "ts"}
MAX_OUTPUT = 200_000_000
MAX_TEXT = 2_000_000


class InputStatus(Exception):
    def __init__(self, status, detail):
        self.status = status
        self.detail = detail


def validate_entries(entries):
    if len(entries) > 1500 or sum(item.file_size for item in entries) > MAX_OUTPUT:
        raise InputStatus("unsupported", "压缩内容超出处理上限")
    if any(item.flag_bits & 1 for item in entries):
        raise InputStatus("locked", "压缩文件需要先解锁")


def detect(name, data):
    ext = Path(name).suffix.lower().lstrip(".")
    if b"%PDF-" in data[:1024]:
        return "pdf"
    if data.startswith(b"\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1"):
        if "EncryptedPackage".encode("utf-16-le") in data:
            raise InputStatus("locked", "Office 文件需要先解锁")
        return {"docx": "doc", "xlsx": "xls", "pptx": "ppt"}.get(ext, ext)
    if data.startswith(b"PK\x03\x04"):
        with zipfile.ZipFile(io.BytesIO(data)) as archive:
            validate_entries(archive.infolist())
            entries = set(archive.namelist())
            for path, kind in (("word/document.xml", "docx"), ("xl/workbook.xml", "xlsx"),
                               ("ppt/presentation.xml", "pptx"), ("META-INF/container.xml", "epub")):
                if path in entries:
                    return kind
            if ext == "xmind" or "content.json" in entries and "metadata.json" in entries:
                return "xmind"
            return "zip"
    if data.startswith((b"\x89PNG\r\n\x1a\n", b"\xff\xd8\xff", b"GIF87a", b"GIF89a")):
        return ext if ext in IMAGES else "png"
    if data.startswith(b"RIFF"):
        return {"WEBP": "webp", "WAVE": "wav", "AVI ": "avi"}.get(data[8:12].decode("ascii", "replace"), ext)
    return {"htm": "html", "mht": "mhtml", "markdown": "md", "tgz": "tar"}.get(ext, ext)


def decode_text(data):
    from charset_normalizer import from_bytes

    for bom, codec in ((b"\xff\xfe\x00\x00", "utf-32"), (b"\x00\x00\xfe\xff", "utf-32"),
                       (b"\xff\xfe", "utf-16"), (b"\xfe\xff", "utf-16")):
        if data.startswith(bom):
            return data.decode(codec)
    if b"\x00" in data[:8192]:
        raise InputStatus("unsupported", "附件已保存，无法识别其正文格式")
    try:
        return data.decode("utf-8-sig")
    except UnicodeDecodeError:
        result = from_bytes(data).best()
        if result is None:
            raise InputStatus("unsupported", "附件已保存，无法识别文本编码")
        return str(result)


def text_document(content, locator=None):
    from docreader.models.document import Document

    return Document(content=content, source_blocks=[{
        "start": 0, "end": len(content), "locator": locator or {"type": "text"},
    }])


def located_text(segments):
    doc = text_document("")
    parts = []
    offset = 0
    doc.source_blocks.clear()
    for text, locator in segments:
        if not text.strip():
            continue
        if parts:
            offset += 2
        parts.append(text)
        doc.source_blocks.append({"start": offset, "end": offset + len(text), "locator": locator})
        offset += len(text)
        if offset > MAX_TEXT:
            break
    doc.content = "\n\n".join(parts)
    return doc


def merge_pdf_ocr(doc, scans):
    if not scans:
        return
    pages = {}
    for block in doc.source_blocks:
        locator = block["locator"]
        page = locator.get("page")
        if locator.get("type") == "pdf" and page in scans:
            pages[page] = max(block["end"], pages.get(page, 0))
    anchors = sorted((pages.get(page, len(doc.content)), page) for page in scans)
    parts, additions, offsets, deltas = [], [], [], [0]
    start = 0
    for at, page in anchors:
        parts.append(doc.content[start:at])
        relative = at + deltas[-1]
        for text, locator in scans[page]:
            if not text.strip():
                continue
            parts.append("\n\n" + text)
            additions.append({"start": relative + 2, "end": relative + 2 + len(text), "locator": locator})
            relative += 2 + len(text)
        start = at
        offsets.append(at)
        deltas.append(relative - at)
    parts.append(doc.content[start:])
    for block in doc.source_blocks:
        block["start"] += deltas[bisect_right(offsets, block["start"])]
        block["end"] += deltas[bisect_left(offsets, block["end"])]
    doc.content = "".join(parts)
    doc.source_blocks = sorted(doc.source_blocks + additions, key=lambda block: block["start"])


def office_blocks(doc, data, kind):
    if doc.source_blocks or kind not in {"docx", "pptx"}:
        return
    if kind == "docx":
        from docx import Document
        from docx.oxml.text.paragraph import CT_P
        from docx.text.paragraph import Paragraph
        from docx.table import Table

        source = Document(io.BytesIO(data))
        units = []
        for block in source.iter_inner_content():
            if isinstance(block._element, CT_P):
                units.append([Paragraph(block._element, source).text])
            else:
                units.append([cell.text for row in Table(block._element, source).rows for cell in row.cells])
    else:
        from pptx import Presentation

        units = [[part for shape in slide.shapes if shape.has_text_frame
                  for part in shape.text.splitlines()] for slide in Presentation(io.BytesIO(data)).slides]
    offset = 0
    field = "block" if kind == "docx" else "slide"
    for index, lines in enumerate(units, 1):
        for text in lines:
            text = text.strip()
            if not text:
                continue
            start = doc.content.find(text, offset)
            if start >= 0:
                offset = start + len(text)
                doc.source_blocks.append({"start": start, "end": offset, "locator": {
                    "type": "docx" if kind == "docx" else "slide", field: index, "mapping": "exact",
                }})


class ParserRun:
    def __init__(self, directory):
        self.directory = directory
        self.assets = []
        self.warnings = []
        self.total = 0
        self.archive_bytes = 0
        self.archive_count = 0
        self.ocr = None

    def save_asset(self, ref, content, member, page=None):
        self.total += len(content)
        if self.total > MAX_OUTPUT or len(self.assets) >= 1500:
            raise InputStatus("unsupported", "解析资源超出处理上限")
        filename = "asset-" + str(len(self.assets))
        path = self.directory / filename
        path.write_bytes(content)
        self.assets.append({"file": filename, "ref": ref, "member": member, "page": page})
        return path

    def recognize(self, path, page, member):
        try:
            if self.ocr is None:
                from rapidocr import RapidOCR

                self.ocr = RapidOCR()
            from PIL import Image
            from io import BytesIO

            with Image.open(path) as image:
                image = image.convert("RGB")
                image.thumbnail((3000, 3000))
                width, height = image.size
                normalized = BytesIO()
                image.save(normalized, format="PNG")
            result = self.ocr(normalized.getvalue())
            lines = []
            for index, text in enumerate(result.txts or ()):
                locator = {"type": "pdf" if page is not None else "image", "method": "ocr"}
                if page is not None:
                    locator["page"] = page
                if result.boxes is not None:
                    box = result.boxes[index]
                    locator["bbox"] = [max(0, min(1, float(value))) for value in
                                       (min(box[:, 0])/width, min(box[:, 1])/height,
                                        max(box[:, 0])/width, max(box[:, 1])/height)]
                lines.append((str(text), locator))
            if not lines:
                self.warnings.append((member or "图片") + (" 第" + str(page) + "页" if page else "") + "未识别到文字")
            return lines
        except Exception:
            self.warnings.append((member or "图片") + (" 第" + str(page) + "页" if page else "") + "的 OCR 失败")
            return []

    def parse(self, name, data, depth=0, member=None, engine=None):
        kind = detect(name, data)
        if kind in {"zip", "tar", "gz", "tgz"}:
            return self.archive(name, data, kind, depth, member)
        if kind in MEDIA:
            return self.media(name, data, member)
        if kind in IMAGES:
            source = self.save_asset(name, data, member)
            return located_text(self.recognize(source, None, member))
        page_count = None
        if kind == "pdf":
            from pypdf import PdfReader

            try:
                reader = PdfReader(io.BytesIO(data), strict=False)
                if reader.is_encrypted and not reader.decrypt(""):
                    raise InputStatus("locked", "PDF 需要先解锁")
                page_count = len(reader.pages)
                if page_count > 1000:
                    raise InputStatus("unsupported", "PDF 页数超出处理上限")
            except InputStatus:
                raise
            except Exception:
                pass
        if kind in {"ppt", "doc"} and not (shutil.which("soffice") or (kind == "doc" and shutil.which("antiword"))):
            raise InputStatus("unsupported", "旧版 Office 需要本地转换器，或重新上传现代格式")
        if kind == "ppt" and shutil.which("soffice") and not os.environ.get("DOCREADER_LIBREOFFICE_PATH"):
            os.environ["DOCREADER_LIBREOFFICE_PATH"] = shutil.which("soffice")
        if kind in {"csv", "tsv"}:
            import csv

            rows = csv.reader(io.StringIO(decode_text(data)), delimiter="\t" if kind == "tsv" else ",")
            return located_text((" | ".join(row), {"type": "sheet", "sheet": name, "row_start": index, "row_end": index})
                                for index, row in enumerate(rows, 1))
        if kind not in PARSERS:
            text = decode_text(data)
            if kind in TEXT or text and sum(not c.isprintable() and c not in "\n\r\t" for c in text[:8192]) < 4:
                return text_document(text)
            raise InputStatus("unsupported", "附件已保存，无法识别其正文格式")

        module, class_name = PARSERS[kind]
        if kind == "pdf" and engine == "layout":
            module, class_name = "opendataloader_parser", "OpenDataLoaderParser"
        if kind == "pdf" and engine == "markitdown":
            module, class_name = "markitdown_parser", "MarkitdownParser"
        parser = getattr(importlib.import_module("docreader.parser." + module), class_name)(file_name=name, file_type=kind)
        scans = {}
        if hasattr(parser, "parse_stream"):
            with parser.parse_stream(data) as result:
                doc = result.document
                self.document_assets(doc, member, scans)
                for resource in result.images:
                    self.render_asset(doc, resource.ref_path, resource.image_data, member, scans)
        else:
            doc = parser.parse(data)
            self.document_assets(doc, member, scans)
        if kind == "pdf":
            if doc.content and not doc.source_blocks and page_count == 1:
                doc.source_blocks = [{"start": 0, "end": len(doc.content),
                                      "locator": {"type": "pdf", "page": 1, "mapping": "exact"}}]
            merge_pdf_ocr(doc, scans)
            if scans and not any(scans.values()) and len(scans) == page_count:
                return text_document("")
        if kind in {"docx", "pptx"}:
            office_blocks(doc, data, kind)
        return doc

    def render_asset(self, doc, ref, content, member, scans):
        types = doc.metadata.get("image_source_types", {})
        if isinstance(types, str):
            try:
                types = json.loads(types)
            except ValueError:
                types = {}
        if not isinstance(types, dict):
            types = {}
        scanned = types.get(ref) == "scanned_pdf" or (
            doc.metadata.get("image_source_type") == "scanned_pdf" and "page_" in ref)
        match = re.search(r"(?:page[_-]?|p)(\d+)(?=\.[^.]+$)", Path(ref).name, re.I) if scanned else None
        page = int(match.group(1)) if match else None
        path = self.save_asset(ref, content, member, page)
        if page is not None:
            scans.setdefault(page, []).extend(self.recognize(path, page, member))

    def document_assets(self, doc, member, scans):
        for ref, value in doc.images.items():
            self.render_asset(doc, ref, base64.b64decode(value), member, scans)

    def account_member(self, size):
        if self.archive_count >= 1500 or self.archive_bytes + size > MAX_OUTPUT:
            raise InputStatus("unsupported", "压缩内容超出处理上限")
        self.archive_count += 1
        self.archive_bytes += size

    def archive(self, name, data, kind, depth, parent):
        if depth >= 2:
            raise InputStatus("unsupported", "压缩文档嵌套过深")
        result = text_document("")
        if kind == "zip":
            with zipfile.ZipFile(io.BytesIO(data)) as archive:
                validate_entries(archive.infolist())
                for item in archive.infolist():
                    if not item.is_dir():
                        self.account_member(item.file_size)
                        self.member(result, item.filename, archive.read(item), depth, parent)
                    if len(result.content) > MAX_TEXT:
                        break
            return result
        try:
            archive = tarfile.open(fileobj=io.BytesIO(data), mode="r|*")
        except tarfile.ReadError:
            if kind != "gz":
                raise
            with gzip.GzipFile(fileobj=io.BytesIO(data)) as stream:
                contents = stream.read(MAX_OUTPUT - self.archive_bytes + 1)
            self.account_member(len(contents))
            self.member(result, Path(name).stem, contents, depth, parent)
        else:
            with archive:
                for item in archive:
                    if not item.isfile():
                        continue
                    self.account_member(item.size)
                    with archive.extractfile(item) as stream:
                        self.member(result, item.name, stream.read(), depth, parent)
                    if len(result.content) > MAX_TEXT:
                        break
        return result

    def member(self, result, name, data, depth, parent):
        path = PurePosixPath(name.replace("\\", "/"))
        if path.is_absolute() or ".." in path.parts or any(part in {"__MACOSX", ".git"} for part in path.parts):
            self.warnings.append("跳过一个无效的压缩成员")
            return
        member = str(path) if not parent else parent + "/" + str(path)
        try:
            doc = self.parse(path.name, data, depth + 1, member)
        except (InputStatus, ValueError, OSError, zipfile.BadZipFile, tarfile.TarError):
            self.warnings.append("无法提取压缩成员 " + member)
            return
        if not doc.content.strip():
            self.warnings.append("压缩成员没有可检索文本 " + member)
            return
        result.content += "\n\n## " + member.replace("\n", " ") + "\n\n"
        start = len(result.content)
        result.content += doc.content
        for block in doc.source_blocks or [{"start": 0, "end": len(doc.content), "locator": {"type": "text"}}]:
            result.source_blocks.append({"start": start + block["start"], "end": start + block["end"],
                                         "locator": {**block["locator"], "member": member}})

    def media(self, name, data, member):
        from imageio_ffmpeg import get_ffmpeg_exe

        source = self.directory / "media-input"
        source.write_bytes(data)
        output = self.directory / "audio-%05d.wav"
        subprocess.run([get_ffmpeg_exe(), "-nostdin", "-v", "error", "-y", "-i", str(source), "-vn",
                        "-ac", "1", "-ar", "16000", "-t", "7200", "-f", "segment",
                        "-segment_time", "90", "-reset_timestamps", "1", str(output)],
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=180, check=True)
        for index, segment in enumerate(sorted(self.directory.glob("audio-*.wav"))):
            self.save_asset(segment.name, segment.read_bytes(), member, index * 90)
            self.assets[-1]["transcribe"] = True
            segment.unlink()
        source.unlink()
        return text_document("")


def main():
    request = json.load(sys.stdin)
    out = Path(request["directory"])
    os.chdir(out)
    run = ParserRun(out)
    try:
        data = Path(request["path"]).read_bytes()
        doc = None
        if request.get("engine") == "web-rendered" and request.get("url"):
            try:
                import asyncio
                from public_dns import configure
                from docreader.parser.web_parser import StdWebParser, extract_markdown_from_html

                configure()
                rendered = asyncio.run(StdWebParser(title=request["name"]).scrape(request["url"]))
                if not rendered.html:
                    raise ValueError("无网页内容")
                content = extract_markdown_from_html(rendered.html) or rendered.visible_text
                if not content.strip():
                    raise ValueError("无网页正文")
                (out / "rendered.html").write_text(rendered.html, encoding="utf8")
                doc = text_document(content, {"type": "web"})
            except Exception:
                run.warnings.append("增强网页解析不可用，已尝试静态快照")
        if doc is None:
            doc = run.parse(request["name"], data, engine=request.get("engine"))
        if len(doc.content) > MAX_TEXT:
            doc.content = doc.content[:MAX_TEXT]
            run.warnings.append("正文超过长度上限，已保留前段内容")
        blocks = [{"start": b["start"], "end": min(b["end"], len(doc.content)), "locator": b["locator"]}
                  for b in doc.source_blocks if b["start"] < min(b["end"], len(doc.content))]
        status = "partial" if run.warnings and doc.content.strip() else "ready"
        if not doc.content.strip() and not any(asset.get("transcribe") for asset in run.assets):
            status = "unsupported"
            run.warnings.append("附件已保存，未提取到可检索文字")
        result = {"status": status, "content": doc.content, "blocks": blocks,
                  "assets": run.assets, "warnings": run.warnings[:100]}
    except InputStatus as error:
        result = {"status": error.status, "content": "", "blocks": [], "assets": [], "warnings": [error.detail]}
    except Exception as error:
        print(type(error).__name__, file=sys.stderr)
        result = {"status": "failed", "content": "", "blocks": [], "assets": [],
                  "warnings": ["解析失败，请校验原文件或选择其他解析器"]}
    (out / "result.json").write_text(json.dumps(result, ensure_ascii=False), encoding="utf-8")


if __name__ == "__main__":
    main()
