"""Fixed document transformations. Neither user nor model code is evaluated."""
import base64
import csv
import ctypes
import io
import json
import math
import resource
import sys
import zipfile


def restrict():
    resource.setrlimit(resource.RLIMIT_AS, (480 << 20, 480 << 20))
    resource.setrlimit(resource.RLIMIT_CPU, (10, 10))
    resource.setrlimit(resource.RLIMIT_FSIZE, (0, 0))
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    # Linux libseccomp. Refuse to start a conversion without the filter.
    lib = ctypes.CDLL("libseccomp.so.2")
    lib.seccomp_init.restype = ctypes.c_void_p
    ctx = ctypes.c_void_p(lib.seccomp_init(0x7fff0000))
    if not ctx.value:
        raise RuntimeError()
    for name in ("socket", "socketpair", "connect", "execve", "execveat", "clone",
                 "clone3", "fork", "vfork", "ptrace", "process_vm_readv",
                 "process_vm_writev", "io_uring_setup", "mount", "unshare"):
        nr = lib.seccomp_syscall_resolve_name(name.encode())
        if nr < 0 and name in ("fork", "vfork"):
            continue
        if nr < 0 or lib.seccomp_rule_add(ctx, 0x00050001, nr, 0):
            raise RuntimeError()
    if lib.seccomp_load(ctx):
        raise RuntimeError()


def check(ok):
    if not ok:
        raise ValueError("unsupported or oversized document")


def office(raw, kind):
    from defusedxml import ElementTree
    root = {"docx": "word/document.xml", "pptx": "ppt/presentation.xml",
            "xlsx": "xl/workbook.xml"}[kind]
    with zipfile.ZipFile(io.BytesIO(raw)) as z:
        names = z.namelist()
        check(root in names and len(names) == len(set(names)) <= 768)
        check(sum(f.file_size for f in z.infolist()) <= 32 << 20)
        for name in names:
            key = name.lower()
            check(".." not in key and not key.startswith("/") and "\\" not in key)
            check(not any(s in key for s in ("activex", "embeddings/", "externallinks/", "vbaproject")))
            check(not key.endswith(".bin") or "/printersettings/printersettings" in key)
            if key.endswith((".rels", ".xml")):
                data = z.read(name)
                check(b"macroenabled" not in data.lower())
                tree = ElementTree.fromstring(data, forbid_dtd=True)
                if key.endswith(".rels"):
                    check(all(r.get("TargetMode", "Internal") == "Internal" for r in tree))


def table(rows):
    out = io.StringIO()
    writer = csv.writer(out)
    sums = {}
    for index, row in enumerate(rows):
        check(index < 5000 and len(row) <= 100)
        writer.writerow(["" if v is None else str(v) for v in row])
        check(out.tell() <= 100000)
        for col, value in enumerate(row):
            try:
                x = float(value)
            except (ValueError, TypeError):
                continue
            if math.isfinite(x):
                count, total = sums.get(col, (0, 0))
                sums[col] = (count + 1, total + x)
    return out.getvalue() + "".join(
        f"第 {col+1} 欄共 {n} 個數字，合計 {total:.12g}，平均 {total/n:.12g}\n"
        for col, (n, total) in sums.items())


def extract(raw, kind):
    src = io.BytesIO(raw)
    if kind in ("docx", "xlsx", "pptx"):
        office(raw, kind)
    if kind in ("txt", "md", "csv"):
        text = raw.decode("utf-8-sig")
        check("\0" not in text)
        if kind == "csv":
            text = table(csv.reader(io.StringIO(text)))
    elif kind == "docx":
        from docx import Document
        doc = Document(src)
        text = "\n".join(p.text for p in doc.paragraphs)
        for t in doc.tables:
            text += "\n" + table(([c.text for c in row.cells] for row in t.rows))
    elif kind == "xlsx":
        from openpyxl import load_workbook
        book = load_workbook(src, read_only=True, data_only=True, keep_links=False)
        check(len(book.worksheets) <= 20)
        text = ""
        for sheet in book.worksheets:
            check((sheet.max_column or 0) <= 100 and (sheet.max_row or 0) <= 5000)
            text += sheet.title + "\n" + table(sheet.values)
        book.close()
    elif kind == "pptx":
        from pptx import Presentation
        slides = Presentation(src).slides
        text = "\n".join(f"第 {i+1} 張\n" + "\n".join(s.text for s in slide.shapes
                            if s.has_text_frame) for i, slide in enumerate(slides))
    elif kind == "pdf":
        from pypdf import PdfReader
        check(raw.startswith(b"%PDF-"))
        doc = PdfReader(src, strict=True)
        check(not doc.is_encrypted and len(doc.pages) <= 80)
        text = "\n".join(p.extract_text() for p in doc.pages)
    elif kind in ("png", "jpg", "jpeg"):
        from PIL import Image, ImageOps
        with Image.open(src, formats=["PNG" if kind == "png" else "JPEG"]) as im:
            check(im.width * im.height <= 16000000 and not getattr(im, "is_animated", False))
            im.thumbnail((768, 768))
            out = io.BytesIO()
            # Rebuild pixels without EXIF, embedded comments or profiles.
            clean = ImageOps.exif_transpose(im).convert("RGB")
            clean.info.clear()
            clean.quantize(256).save(out, format="PNG")
            return {"image": base64.b64encode(out.getvalue()).decode()}
    else:
        raise ValueError()
    check(0 < len(text.strip()) and len(text.encode()) <= 120000)
    return {"text": text}


def render(text, kind):
    check(0 < len(text.strip()) and len(text.encode()) <= 100000)
    out = io.BytesIO()
    if kind == "txt":
        out.write(text.encode())
    elif kind == "docx":
        from docx import Document
        doc = Document()
        for line in text.splitlines():
            if line.startswith("# "):
                doc.add_heading(line[2:], level=1)
            else:
                doc.add_paragraph(line)
        doc.save(out)
    elif kind == "pptx":
        from pptx import Presentation
        deck = Presentation()
        pages = text.strip().split("\n---\n")
        check(len(pages) <= 32)
        for page in pages:
            title, _, body = page.strip().partition("\n")
            slide = deck.slides.add_slide(deck.slide_layouts[1])
            slide.shapes.title.text = title.lstrip("# ")
            slide.placeholders[1].text = body
        deck.save(out)
    elif kind in ("xlsx", "chart"):
        import xlsxwriter
        book = xlsxwriter.Workbook(out, {"in_memory": True, "strings_to_formulas": False,
                                         "strings_to_urls": False})
        sheet = book.add_worksheet("Data")
        rows = list(csv.reader(io.StringIO(text), strict=True))
        check(1 < len(rows) <= 5000 and 1 <= len(rows[0]) <= 100)
        for i, row in enumerate(rows):
            check(len(row) == len(rows[0]))
            for j, val in enumerate(row):
                check(len(val) < 32000)
                try:
                    num = float(val)
                    if i == 0 or not math.isfinite(num) or val.startswith("0") and not val.startswith("0."):
                        raise ValueError()
                    sheet.write_number(i, j, num)
                except ValueError:
                    check(not (kind == "chart" and j == 1 and i > 0))
                    sheet.write_string(i, j, val)
        sheet.freeze_panes(1, 0)
        if kind == "chart":
            check(len(rows[0]) >= 2)
            chart = book.add_chart({"type": "column"})
            chart.add_series({"categories": ["Data", 1, 0, len(rows)-1, 0],
                              "values": ["Data", 1, 1, len(rows)-1, 1]})
            sheet.insert_chart("E2", chart)
        book.close()
    else:
        raise ValueError()
    return {"data": base64.b64encode(out.getvalue()).decode()}


if __name__ == "__main__":
    restrict()
    job = json.load(sys.stdin.buffer)
    answer = (extract(base64.b64decode(job["data"], validate=True), job["kind"])
              if "data" in job else render(job["text"], job["kind"]))
    print(json.dumps(answer, ensure_ascii=False))
