"""Writes the test files of internal/markitdown/testdata/corpus.

    PYTHONPATH=<xlwt, reportlab and python-docx> <reference>/.venv/bin/python tools/markitdown/corpus.py <directory>

record.py then records what the reference makes of them.
"""

import datetime
import io
import json
import sys
import zipfile
from pathlib import Path

import docx
import openpyxl
import pptx
import pptx.chart.data
import pptx.enum.chart
import xlwt
from PIL import Image
from reportlab.lib import pdfencrypt
from reportlab.lib.styles import getSampleStyleSheet
from reportlab.pdfbase import pdfmetrics
from reportlab.pdfbase.cidfonts import UnicodeCIDFont
from reportlab.pdfbase.ttfonts import TTFont
from reportlab.pdfgen import canvas
from reportlab.platypus import BaseDocTemplate, Frame, PageBreak, PageTemplate, Paragraph, SimpleDocTemplate, Table, TableStyle

OUT = Path(sys.argv[1])


def put(name: str, data) -> None:
    (OUT / name).write_bytes(data if isinstance(data, bytes) else data.encode())


def texts() -> None:
    put("plain.txt", "First line  \r\nsecond\tline\r\n\r\n\r\n\r\nПривет, 世界! \u00a0\n")
    put("bom.txt", b"\xef\xbb\xbfWith a byte order mark\n")
    put("german-cp1252.txt", ("Grüße aus München. Die Straße ist lang und die Bäume blühen schön.\n" * 3).encode("cp1252"))
    put("russian-cp1251.txt", ("Привет, это обычный текст на русском языке. Мы проверяем кодировку файла.\n" * 3).encode("cp1251"))
    put("japanese-sjis.txt", ("これは日本語のテキストです。文字コードの判定を確認しています。\n" * 3).encode("shift_jis"))
    put("utf16.txt", "UTF-16 text with ümlauts\nand two lines\n".encode("utf-16"))
    put("notes.md", "# Title\n\n* item *one*\n* item two\n\n\n\n```\ncode   \n```\n")
    put("data.json", json.dumps({"name": "Ünicode", "list": [1, 2.5, None], "nested": {"a": "b"}}, indent=2))
    put("lines.jsonl", '{"a": 1}\n{"a": 2}\n')
    put("config.yaml", "name: test\nitems:\n  - one\n  - two\n")
    put("script.py", 'def f(x):\n    """Doc."""\n    return x * 2\n')
    put("server.log", "2026-01-01 12:00:00 INFO started\n2026-01-01 12:00:01 WARN slow_query took 12s\n")
    put("data.xml", '<?xml version="1.0"?>\n<catalog>\n  <book id="1"><title>One &amp; two</title></book>\n</catalog>\n')
    put("drawing.svg", '<svg xmlns="http://www.w3.org/2000/svg"><text>Label</text></svg>\n')
    put("noext", "A file without an extension\nstill is text.\n")
    put("letter.eml", "From: a@example.com\r\nTo: b@example.com\r\nSubject: Hello\r\nMIME-Version: 1.0\r\n"
        "Content-Type: text/plain; charset=utf-8\r\n\r\nHi B,\r\n\r\nsee you.\r\n")


def csvs() -> None:
    put("simple.csv", "name,age,city\nAnna,30,Berlin\nBob,,Paris\n")
    put("hard.csv", '\n\n"a ""quoted"" one",b|c,d\\|e\n\n\n1,"line\nbreak",3,4,5\n\n"open",x"y,\n\n\n')
    put("semicolon.csv", "a;b;c\n1;2;3\n")
    put("bom.csv", b"\xef\xbb\xbfid,wert\r\n1,\xc3\xbc\r\n")
    put("cp1252.csv", "Straße,Größe\nHauptstraße,groß\nMühlweg,größer\n".encode("cp1252"))


def notebooks() -> None:
    put("book.ipynb", json.dumps({"cells": [
        {"cell_type": "markdown", "source": ["# Report\n", "Some *text*"]},
        {"cell_type": "code", "source": ["import os\n", "print(1)"], "outputs": [{"text": ["1\n"]}]},
        {"cell_type": "raw", "source": "raw text"},
        {"cell_type": "unknown", "source": "x"},
        {"cell_type": "code", "source": []},
    ], "metadata": {}, "nbformat": 4, "nbformat_minor": 5}))
    put("disguised.json", json.dumps({"cells": [{"cell_type": "markdown", "source": ["in a json"]}], "nbformat": 4, "nbformat_minor": 5}))
    put("broken.ipynb", '{"cells": [')


HTML_RICH = """<!DOCTYPE html>
<html><head><title>Page  title</title><style>p { color: red }</style><script>var a = "<p>no</p>";</script></head>
<body>
<h1>Main <em>heading</em></h1>
<p>A paragraph with <b>bold</b>, <i> italic </i>, <u>underlined</u>, <s>struck</s>, <code>co`de</code>
and a_name *star* &amp; &copy; &#8364; &#x41; &nbsp;end.<br>New line<br/>another</p>
<!-- a comment -->
<h2>Lists</h2>
<ul><li>one</li><li>two<ul><li>nested</li><li>again<ul><li>deep</li></ul></li></ul></li></ul>
<ol start="3"><li>three</li><li><p>four</p><p>more</p></li></ol>
<dl><dt>Term</dt><dd>Definition<br>second line</dd></dl>
<blockquote>Quoted<p>text</p></blockquote>
<h3>Links</h3>
<p><a href="https://example.com/a b?q=1#f" title='A "title"'>link</a> <a href="javascript:void(0)">js</a>
<a href="/rel/путь%20x">relative</a> <a href="https://example.com/">https://example.com/</a> <a>none</a> <a href="mailto:x@example.com">mail</a></p>
<p><img src="data:image/png;base64,AAAA" alt="inline
image"> <img src="pic.png" title="T"> <img data-src="lazy.png" src="data:x"></p>
<table><caption>Cap</caption><thead><tr><th>A</th><th>B</th></tr></thead><tbody><tr><td>1</td><td>x<br>y</td></tr>
<tr><td colspan="2">wide</td></tr></tbody></table>
<table><tr><td>no</td><td>head</td></tr><tr><td><p>p in cell</p></td><td><img src="i.png" alt="img"></td></tr></table>
<pre>
  keep   this
    layout *here*
</pre>
<hr>
<div>div <span>span</span></div><section>section</section>
<input type="checkbox" checked> done <input type=checkbox> open <input type="text" value="v">
<q>quote</q> H<sub>2</sub>O x<sup>2</sup> <kbd>Ctrl</kbd>
<video src="v.mp4" poster="p.png">movie</video>
</body></html>
"""


def htmls() -> None:
    put("rich.html", HTML_RICH)
    put("fragment.html", "<p>one</p>two <b>three</b>\n<p>four")
    put("broken.html", "<div class=a id='x' data-y=\"z><p>lost & found &notanentity; &amp &#99999999; <b>bold<i>both</b>after</i>"
        "<br></br></p></p><p/>next<td>cell</td><li>item<foo:bar>x</foo:bar>&#x</div> < 3 <3 &")
    put("sections.html", "<body><![CDATA[cdata text]]><?php echo 1 ?><!ELEMENT x><p>after</p><textarea>  a\n b </textarea><script>never closed")
    put("latin.html", '<html><head><meta charset="iso-8859-1"></head><body><p>Grüße, naïve café</p></body></html>'.encode("latin-1"))
    put("deep.html", "<div>" * 600 + "deep <b>text</b>" + "</div>" * 600)
    put("page.xhtml", '<?xml version="1.0" encoding="utf-8"?><html xmlns="http://www.w3.org/1999/xhtml"><body><p>XHTML<br/>text</p></body></html>')


RSS = """<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:content="http://purl.org/rss/1.0/modules/content/"><channel xml:base="https://example.com/feed/">
<title>
  The feed
</title><link>https://example.com</link><description>About &lt;b&gt;things&lt;/b&gt;</description>
<item><title>First</title><pubDate>Mon, 05 Jan 2026 10:00:00 GMT</pubDate>
<description>&lt;p&gt;Hello &lt;a href="post/1"&gt;there&lt;/a&gt;&lt;/p&gt;</description>
<content:encoded><![CDATA[<h2>Body</h2><p>Text <img src="/a.png"></p>]]></content:encoded></item>
<item><title>Second</title><description>plain &amp;amp; simple</description></item>
<item><description>No title</description></item>
</channel></rss>
"""

ATOM = """<?xml version="1.0"?>
<feed xmlns="http://www.w3.org/2005/Atom" xml:base="http://example.org/">
<title type="html">Atom &lt;p&gt;feed&lt;/p&gt;</title><subtitle>sub</subtitle>
<entry><title>One</title><updated>2026-01-01T00:00:00Z</updated><summary>first line
    indented
      more</summary>
<content type="xhtml"><div xmlns="http://www.w3.org/1999/xhtml"><p>XHTML <a href="x">link</a> &lt;kept&gt;</p></div></content></entry>
<entry xml:base="sub/"><title>Two</title><content type="html">&lt;a href="y"&gt;y&lt;/a&gt;</content></entry>
<entry><title>Three</title><content type="image/png">AAAA</content></entry>
</feed>
"""


def feeds() -> None:
    put("feed.rss", RSS)
    put("feed.xml", ATOM)
    put("feed.atom", ATOM.replace("<entry", "<x").replace("</entry", "</x"))


def zipped(files: dict) -> bytes:
    out = io.BytesIO()
    with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as z:
        for name, data in files.items():
            z.writestr(zipfile.ZipInfo(name, (2026, 1, 1, 0, 0, 0)), data, zipfile.ZIP_DEFLATED)
    return out.getvalue()


def archives() -> None:
    inner = zipped({"deep.txt": "inner text\n"})
    put("files.zip", zipped({"readme.txt": "Read me  \n", "dir/": "", "dir/table.csv": "a,b\n1,2\n", "dir/page.html": "<h1>Hi</h1>",
                             "inner.zip": inner, "blob.bin": bytes(range(256)) * 4, "pic.png": png()}))
    put("empty.zip", zipped({}))
    put("broken.zip", zipped({"a.txt": "cut off"})[:40])
    put("bomb.zip", zipped({"zeros.txt": b"0" * 40_000_000}))
    opf = """<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" xmlns:dc="http://purl.org/dc/elements/1.1/">
<metadata><dc:title>A <b>Book</b></dc:title><dc:creator>Ann</dc:creator><dc:creator>Ben</dc:creator><dc:language>en</dc:language>
<dc:date> 2026 </dc:date></metadata>
<manifest><item id="c2" href="two%20b.xhtml"/><item id="c1" href="../one.html"/><item id="no" href="missing.html"/></manifest>
<spine><itemref idref="c1"/><itemref idref="no"/><itemref idref="c2"/><itemref idref="zz"/></spine></package>"""
    put("book.epub", zipped({
        "mimetype": "application/epub+zip",
        "META-INF/container.xml": '<container><rootfiles><rootfile full-path="OEBPS/x/content.opf"/></rootfiles></container>',
        "OEBPS/x/content.opf": opf,
        "OEBPS/one.html": "<html><body><h1>Chapter 1</h1><p>Text é</p></body></html>",
        "OEBPS/x/two b.xhtml": "<html><head><title>t</title></head><body><h1>Chapter 2</h1><ul><li>x</li></ul></body></html>",
    }))


def png(size=(4, 3), color=(200, 30, 30)) -> bytes:
    out = io.BytesIO()
    Image.new("RGB", size, color).save(out, "PNG")
    return out.getvalue()


def images() -> None:
    put("red.png", png())
    out = io.BytesIO()
    Image.new("RGB", (4, 3)).save(out, "JPEG")
    put("black.jpg", out.getvalue())
    put("renamed.dat", png())
    out = io.BytesIO()
    Image.new("P", (4, 3)).save(out, "GIF")
    put("animation.gif", out.getvalue())


def workbooks() -> None:
    day, moment = datetime.datetime(2026, 3, 4), datetime.datetime(2026, 3, 4, 13, 30, 15)
    rows = [
        ["Name", "Count", "Price", "Share", "When", "Moment", "Flag", "Note", "Name", None],
        ["Alpha", 1, 2.5, 0.25, day, moment, True, "a  b", "x", "tail"],
        ["Beta|pipe", 20, 1234567.891, 0.3333333333, day, moment, False, "line\nbreak", "y", None],
        ["*star*", 300, 3, None, None, moment, True, None, "z", 7],
        ["NA", -4, 0.000001, 1, day, None, False, "<b>&amp;", None, None],
    ]
    wb = openpyxl.Workbook()
    ws = wb.active
    ws.title = "Main sheet"
    for r in rows:
        ws.append(r)
    for r in ws.iter_rows(min_row=2, min_col=4, max_col=4):
        r[0].number_format = "0.0%"
    other = wb.create_sheet("Второй")
    other["B3"], other["C3"], other["B5"] = "gap", 2026, "=1+1"
    other["C5"], other["C6"], other["D6"] = datetime.time(8, 30), "#N/A", datetime.timedelta(hours=30, minutes=5)
    other["D6"].number_format = "[h]:mm"
    other["E6"] = "007"
    wb.create_sheet("Empty")
    wb.create_sheet("Header").append(["one", 2, 3.5])
    out = io.BytesIO()
    wb.save(out)
    put("book.xlsx", out.getvalue())

    old = xlwt.Workbook()
    sheet = old.add_sheet("Main sheet")
    dates, moments = xlwt.easyxf(num_format_str="YYYY-MM-DD"), xlwt.easyxf(num_format_str="YYYY-MM-DD hh:mm:ss")
    for y, r in enumerate(rows):
        for x, v in enumerate(r):
            if v is not None:
                sheet.write(y, x, v, dates if v is day else moments if v is moment else xlwt.Style.default_style)
    second = old.add_sheet("Второй")
    second.write(2, 1, "gap")
    second.write(4, 2, xlwt.Formula("1+1"))
    second.write(5, 3, datetime.time(8, 30), xlwt.easyxf(num_format_str="h:mm"))
    for i in range(1200):
        second.write(6 + i, 0, f"long shared string number {i} with some " + ("żółć" if i % 3 else "plain") + " text")
    old.add_sheet("Empty")
    out = io.BytesIO()
    old.save(out)
    put("book.xls", out.getvalue())
    put("table.xls", "<html><body><table><tr><th>a</th></tr><tr><td>1</td></tr></table></body></html>")


W = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
OFFICE = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
WORD_SPACES = (
    f'xmlns:w="{W}" xmlns:r="{OFFICE}" xmlns:m="http://schemas.openxmlformats.org/officeDocument/2006/math" '
    'xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing" '
    'xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:v="urn:schemas-microsoft-com:vml" '
    'xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006" xmlns:o="urn:schemas-microsoft-com:office:office" '
    'xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture" '
    'xmlns:w14="http://schemas.microsoft.com/office/word/2010/wordml"'
)


def rels(*items) -> str:
    return '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">' + "".join(
        f'<Relationship Id="{i}" Type="{OFFICE}/{k}" Target="{t}"{m}/>' for i, k, t, m in items) + "</Relationships>"


def picture() -> bytes:
    out = io.BytesIO()
    Image.new("RGB", (8, 8), (200, 30, 30)).save(out, "PNG")
    return out.getvalue()


def documents() -> None:
    doc = docx.Document()
    doc.add_heading("Quarterly report", 0)
    doc.add_heading("Results & outlook", 1)
    p = doc.add_paragraph("Plain, ")
    p.add_run("bold").bold = True
    p.add_run(" and ")
    r = p.add_run("both ")
    r.bold = r.italic = True
    p.add_run("underlined").underline = True
    p.add_run(" x")
    p.add_run("2").font.superscript = True
    p.add_run(" H")
    p.add_run("2").font.subscript = True
    p.add_run(" ")
    p.add_run("gone").font.strike = True
    p.add_run(" ")
    p.add_run("twice").font.double_strike = True
    p.add_run(" a*b_c <tag> & \u201cquotes\u201d\nnew line\ttab")
    for t in ("one", "two"):
        doc.add_paragraph(t, "List Bullet")
    for t in ("nested a", "nested b"):
        doc.add_paragraph(t, "List Bullet 2")
    doc.add_paragraph("three", "List Bullet")
    for t in ("first", "second"):
        doc.add_paragraph(t, "List Number")
    doc.add_heading("Table", 2)
    t = doc.add_table(rows=4, cols=3, style="Table Grid")
    for y, row in enumerate([("Region", "Sales", "Note"), ("North", "10", "a | b"), ("South", "20", "two\nlines"), ("West", "", "x")]):
        for x, v in enumerate(row):
            t.cell(y, x).text = v
    t.cell(3, 0).merge(t.cell(3, 1))
    t.cell(1, 2).merge(t.cell(2, 2))
    inner = t.cell(3, 2).add_table(1, 2)
    inner.cell(0, 0).text, inner.cell(0, 1).text = "in", "ner"
    doc.add_paragraph()
    doc.add_picture(io.BytesIO(picture()))
    doc.add_paragraph("A quote", "Intense Quote")
    doc.add_page_break()
    doc.add_heading("Приложение", 3)
    doc.add_paragraph("Последний абзац.")
    doc.sections[0].header.paragraphs[0].text = "Header text"
    out = io.BytesIO()
    doc.save(out)
    put("report.docx", out.getvalue())

    def t(s, props=""):
        return f'<w:r>{props and f"<w:rPr>{props}</w:rPr>"}<w:t xml:space="preserve">{s}</w:t></w:r>'

    def mr(s):
        return f"<m:r><m:t>{s}</m:t></m:r>"

    def field(kind, extra=""):
        return f'<w:r><w:fldChar w:fldCharType="{kind}">{extra}</w:fldChar></w:r>'

    def item(num, level, s):
        return f'<w:p><w:pPr><w:numPr><w:ilvl w:val="{level}"/><w:numId w:val="{num}"/></w:numPr></w:pPr>{t(s)}</w:p>'

    def math(body):
        return f"<m:oMath>{body}</m:oMath>"

    pic = '<a:graphic><a:graphicData><pic:pic><pic:blipFill><a:blip r:embed="img"/></pic:blipFill></pic:pic></a:graphicData></a:graphic>'
    cell = lambda s, props="": f"<w:tc><w:tcPr>{props}</w:tcPr><w:p>{t(s)}</w:p></w:tc>"
    formulas = [
        f"<m:sSup><m:e>{mr('x')}</m:e><m:sup>{mr('2')}</m:sup></m:sSup>{mr('+α≤∞')}",
        f"<m:f><m:fPr/><m:num>{mr('a')}</m:num><m:den>{mr('b_1')}</m:den></m:f>",
        f'<m:f><m:fPr><m:type m:val="lin"/></m:fPr><m:num>{mr("a")}</m:num><m:den>{mr("b")}</m:den></m:f>',
        f"<m:rad><m:radPr/><m:deg/><m:e>{mr('x')}</m:e></m:rad><m:rad><m:deg>{mr('3')}</m:deg><m:e>{mr('y')}</m:e></m:rad>",
        f'<m:nary><m:naryPr><m:chr m:val="∑"/></m:naryPr><m:sub>{mr("i=1")}</m:sub><m:sup>{mr("n")}</m:sup><m:e>{mr("i")}</m:e></m:nary>',
        f'<m:d><m:dPr><m:begChr m:val="["/><m:endChr m:val=""/></m:dPr><m:e>{mr("z")}</m:e></m:d>',
        f"<m:func><m:fName>{mr('si')}{mr('n')}</m:fName><m:e>{mr('θ')}</m:e></m:func><m:func><m:fName>{mr('foo')}</m:fName><m:e>{mr('q')}</m:e></m:func>",
        f"<m:func><m:fName><m:limLow><m:e>{mr('lim')}</m:e><m:lim>{mr('x→0')}</m:lim></m:limLow></m:fName><m:e>{mr('f')}</m:e></m:func>",
        f'<m:acc><m:accPr><m:chr m:val="\u20d7"/></m:accPr><m:e>{mr("v")}</m:e></m:acc><m:bar><m:barPr><m:pos m:val="bot"/></m:barPr><m:e>{mr("w")}</m:e></m:bar>',
        f"<m:m><m:mPr/><m:mr><m:e>{mr('1')}</m:e><m:e>{mr('2')}</m:e></m:mr><m:mr><m:e>{mr('3')}</m:e><m:e>{mr('4')}</m:e></m:mr></m:m>",
        f"<m:eqArr><m:e>{mr('a')}</m:e><m:e>{mr('b')}</m:e></m:eqArr><m:sPre><m:e>{mr('lost')}</m:e></m:sPre>",
        f"<m:groupChr><m:groupChrPr/><m:e>{mr('g')}</m:e></m:groupChr><m:limUpp><m:e>{mr('u')}</m:e><m:lim>{mr('def')}</m:lim></m:limUpp>",
    ]
    box = '<w14:checkbox><w14:checked w14:val="1"/></w14:checkbox>'
    body = "".join([
        f'<w:p><w:pPr><w:pStyle w:val="T"/></w:pPr>{t("A titled part")}</w:p>',
        f'<w:p>{t("See ")}<w:hyperlink r:id="link" w:anchor="part">{t("the site", chr(60) + "w:b/>")}</w:hyperlink>{t(" or ")}<w:hyperlink w:anchor="mark">{t("the mark")}</w:hyperlink>.</w:p>',
        f'<w:p><w:bookmarkStart w:id="1" w:name="mark"/>{t("Marked")}<w:bookmarkEnd w:id="1"/>{t(" text")}</w:p>',
        f'<w:p>{field("begin")}<w:r><w:instrText> HYPERLINK "https://example.com/field" </w:instrText></w:r>{field("separate")}{t("field link")}{field("end")}{t(" after")}</w:p>',
        f'<w:p>{field("begin", "<w:ffData><w:checkBox><w:default w:val=" + chr(34) + "1" + chr(34) + "/></w:checkBox></w:ffData>")}<w:r><w:instrText>FORMCHECKBOX</w:instrText></w:r>{field("end")}{t(" agreed")}</w:p>',
        f'<w:p><w:sdt><w:sdtPr>{box}</w:sdtPr><w:sdtContent>{t("☒")}</w:sdtContent></w:sdt>{t(" done")}</w:p>',
        f'<w:p>{t("kept ")}<w:del><w:r><w:delText>deleted</w:delText></w:r></w:del><w:ins>{t("inserted")}</w:ins></w:p>',
        f'<w:p><w:pPr><w:rPr><w:del/></w:rPr></w:pPr>{t("Joined ")}</w:p><w:p>{t("paragraphs")}</w:p>',
        f'<w:p>{t("Struck", "<w:dstrike/>")}{t(" off", "<w:strike w:val=" + chr(34) + "0" + chr(34) + "/>")}<w:r><w:sym w:font="Wingdings" w:char="F0FC"/><w:sym w:font="Symbol" w:char="61"/><w:noBreakHyphen/><w:softHyphen/></w:r></w:p>',
        f'<w:p>{t("A note")}<w:r><w:footnoteReference w:id="2"/></w:r>{t(" and an end note")}<w:r><w:endnoteReference w:id="3"/></w:r><w:r><w:commentReference w:id="0"/></w:r></w:p>',
        f'<w:p><mc:AlternateContent><mc:Choice Requires="wps"><w:r>{t("new")}</w:r></mc:Choice><mc:Fallback><w:r><w:pict><v:shape><v:textbox><w:txbxContent><w:p>{t("Box text")}</w:p></w:txbxContent></v:textbox></v:shape></w:pict></w:r></mc:Fallback></mc:AlternateContent>{t("Around the box")}</w:p>',
        f'<w:p><w:r><w:drawing><wp:inline><wp:docPr id="1" name="p" descr="A red [square]"><a:hlinkClick r:id="link"/></wp:docPr>{pic}</wp:inline></w:drawing></w:r><w:r><w:pict><v:shape><v:imagedata r:id="img" o:title="old"/></v:shape></w:pict></w:r></w:p>',
        item(1, 0, "bullet"), item(1, 1, "number inside"), item(1, 2, "deep"), item(1, 0, "bullet again"), item(2, 0, "linked list"),
        f'<w:p><w:pPr><w:pStyle w:val="Listed"/></w:pPr>{t("by style")}</w:p>',
        f'<w:tbl><w:tr><w:trPr><w:tblHeader/></w:trPr>{cell("H1")}{cell("H2", chr(60) + "w:gridSpan w:val=" + chr(34) + "2" + chr(34) + "/>")}</w:tr>'
        f'<w:tr>{cell("a", "<w:vMerge w:val=" + chr(34) + "restart" + chr(34) + "/>")}{cell("b")}{cell("c")}</w:tr>'
        f'<w:tr>{cell("", "<w:vMerge/>")}{cell("d")}{cell("e")}</w:tr><w:tr><w:trPr><w:del/></w:trPr>{cell("x")}</w:tr></w:tbl>',
        f'<w:p>{t("Inline ")}{math(formulas[0])}{t(" formula")}</w:p>',
        *(f"<w:p><m:oMathPara>{math(f)}</m:oMathPara></w:p>" for f in formulas[1:]),
        "<w:p/><w:p><w:r><w:t> </w:t></w:r></w:p><w:unknown><w:p>lost</w:p></w:unknown>",
        f'<w:p>{t("End", "<w:rStyle w:val=" + chr(34) + "S" + chr(34) + "/>")}</w:p><w:sectPr/>',
    ])

    def level(i, fmt, extra=""):
        return f'<w:lvl w:ilvl="{i}"><w:numFmt w:val="{fmt}"/>{extra}</w:lvl>'

    note = lambda kind, i, s: (f'<w:{kind}s {WORD_SPACES}><w:{kind} w:type="separator" w:id="0"><w:p>{t("----")}</w:p></w:{kind}>'
        f'<w:{kind} w:id="{i}"><w:p><w:r><w:{kind}Ref/></w:r>{t(s)}</w:p></w:{kind}></w:{kind}s>')
    parts = {
        "[Content_Types].xml": '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="png" ContentType="image/png"/></Types>',
        "_rels/.rels": rels(("a", "officeDocument", "word/document.xml", "")),
        "word/document.xml": f'<?xml version="1.0"?><w:document {WORD_SPACES}><w:body>{body}</w:body></w:document>',
        "word/_rels/document.xml.rels": rels(("img", "image", "media/i.png", ""), ("link", "hyperlink", "https://example.com/a?b=1#old", ' TargetMode="External"')),
        "word/media/i.png": picture(),
        "word/styles.xml": f'<w:styles {WORD_SPACES}><w:style w:styleId="T"><w:name w:val="heading 2"/></w:style>'
            '<w:style w:type="character" w:styleId="S"><w:name w:val="Strong"/></w:style><w:style w:type="paragraph"><w:name w:val="none"/></w:style>'
            '<w:style w:type="numbering" w:styleId="NS"><w:pPr><w:numPr><w:numId w:val="3"/></w:numPr></w:pPr></w:style></w:styles>',
        "word/numbering.xml": f'<w:numbering {WORD_SPACES}><w:abstractNum w:abstractNumId="0">{level(0, "bullet")}{level(1, "decimal")}{level(2, "bullet")}</w:abstractNum>'
            f'<w:abstractNum w:abstractNumId="1"><w:numStyleLink w:val="NS"/></w:abstractNum><w:abstractNum w:abstractNumId="2">{level(0, "decimal", "<w:pStyle w:val=" + chr(34) + "Listed" + chr(34) + "/>")}</w:abstractNum>'
            '<w:num w:numId="1"><w:abstractNumId w:val="0"/></w:num><w:num w:numId="2"><w:abstractNumId w:val="1"/></w:num><w:num w:numId="3"><w:abstractNumId w:val="2"/></w:num></w:numbering>',
        "word/footnotes.xml": note("footnote", 2, " The foot note."),
        "word/endnotes.xml": note("endnote", 3, " The end note."),
    }
    put("features.docx", zipped(parts))


def slides() -> None:
    deck = pptx.Presentation()
    cm = pptx.util.Cm
    s = deck.slides.add_slide(deck.slide_layouts[0])
    s.shapes.title.text, s.placeholders[1].text = "Annual *review*", "Subtitle line\nsecond line"
    s = deck.slides.add_slide(deck.slide_layouts[1])
    s.shapes.title.text = "Points"
    frame = s.placeholders[1].text_frame
    frame.text = "First\vafter a break"
    p = frame.add_paragraph()
    p.text, p.level = "Nested", 1
    r = p.add_run()
    r.text, r.font.bold = " and bold", True
    s.shapes.add_textbox(cm(1), cm(0), cm(5), cm(1)).text_frame.text = "Above the title"
    s.notes_slide.notes_text_frame.text = "Say this\nand that"
    s = deck.slides.add_slide(deck.slide_layouts[5])
    t = s.shapes.add_table(3, 3, cm(2), cm(6), cm(12), cm(3)).table
    for y, row in enumerate([("Name", "Qty", "Note"), ("Nut", "5", "a|b <c>"), ("Bolt", "", "two\nlines")]):
        for x, v in enumerate(row):
            t.cell(y, x).text = v
    t.cell(2, 0).merge(t.cell(2, 1))
    pic = s.shapes.add_picture(io.BytesIO(picture()), cm(1), cm(12), cm(2))
    pic._element._nvXxPr.cNvPr.set("descr", "Red [square]\nof 8 pixels")
    plain = s.shapes.add_picture(io.BytesIO(picture()), cm(5), cm(12), cm(2))
    plain.name = "Лого (new) 1"
    plain._element._nvXxPr.cNvPr.set("descr", "")
    group = s.shapes.add_group_shape()
    group.shapes.add_textbox(cm(3), cm(17), cm(2), cm(1)).text_frame.text = "Lower in the group"
    group.shapes.add_textbox(cm(3), cm(15), cm(2), cm(1)).text_frame.text = "Upper in the group"
    s.shapes.add_connector(1, 0, 0, cm(2), cm(2))
    s.notes_slide
    kinds = pptx.enum.chart.XL_CHART_TYPE
    for kind, title in ((kinds.COLUMN_CLUSTERED, "Sales"), (kinds.LINE, None), (kinds.PIE, ""), (kinds.THREE_D_COLUMN, "Deep")):
        s = deck.slides.add_slide(deck.slide_layouts[6])
        data = pptx.chart.data.CategoryChartData()
        data.categories = ["Q1", "Q2", "Q3"]
        data.add_series("North", (19.2, 21, None))
        if kind != kinds.PIE:
            data.add_series("South", (1e-7, 1234567890123, -3))
        c = s.shapes.add_chart(kinds.COLUMN_CLUSTERED if kind == kinds.THREE_D_COLUMN else kind, cm(1), cm(1), cm(10), cm(8), data).chart
        if kind == kinds.THREE_D_COLUMN:
            bar = c._chartSpace.chart.plotArea[1]
            bar.tag = bar.tag.replace("barChart", "bar3DChart")
        if title is not None:
            c.has_title = True
            c.chart_title.text_frame.text = title
    s = deck.slides.add_slide(deck.slide_layouts[6])
    data = pptx.chart.data.XyChartData()
    for x, y in ((1, 2), (3, 4.5)):
        data.series_lst = getattr(data, "series_lst", None) or [data.add_series("Points")]
        data.series_lst[0].add_data_point(x, y)
    s.shapes.add_chart(kinds.XY_SCATTER, cm(1), cm(1), cm(10), cm(8), data)
    deck.slides.add_slide(deck.slide_layouts[6])
    out = io.BytesIO()
    deck.save(out)
    put("deck.pptx", out.getvalue())


def pdf(draw, **options) -> bytes:
    buf = io.BytesIO()
    c = canvas.Canvas(buf, pagesize=(595, 842), invariant=1, **options)
    draw(c)
    c.save()
    return buf.getvalue()


def story(items: list, make=SimpleDocTemplate) -> bytes:
    buf = io.BytesIO()
    make(buf, pagesize=(595, 842), invariant=1).build(items)
    return buf.getvalue()


def pdfs() -> None:
    style = getSampleStyleSheet()
    text = "The harbour master writes down every boat that leaves before the morning tide comes in. "
    prose = [
        Paragraph("Harbour rules", style["Title"]),
        Paragraph("Leaving", style["Heading1"]),
        Paragraph(text * 6, style["Normal"]),
        Paragraph(text * 3 + "<b>No boat</b> leaves <i>without</i> a <super>1</super> light.", style["Normal"]),
        Paragraph("Coming back", style["Heading2"]),
        *[Paragraph(f"\u2022 rule {i}: {text}", style["Normal"]) for i in range(1, 5)],
        PageBreak(),
        *[Paragraph(text * n, style["BodyText"]) for n in (9, 12, 4)],
    ]
    put("prose.pdf", story(prose))
    rows = [["Boat", "Length", "Berth", "Paid until"]]
    rows += [[name, f"{n}.5 m", f"B-{n}", f"2024-0{n}-15"] for n, name in enumerate(("Anna", "Sea Bird", "Old Tom", "Lina"), 4)]
    put(
        "table.pdf",
        story(
            [
                Paragraph("Berths", style["Title"]),
                Paragraph(text, style["Normal"]),
                Table(rows, colWidths=[130, 90, 90, 100], style=TableStyle([("GRID", (0, 0), (-1, -1), 1, (0, 0, 0))])),
                Paragraph("Paid at the office.", style["Normal"]),
                PageBreak(),
                Paragraph(text * 4, style["Normal"]),
            ]
        ),
    )

    def columns(buf, **options):
        doc = BaseDocTemplate(buf, **options)
        doc.addPageTemplates(PageTemplate(frames=[Frame(50, 60, 235, 720), Frame(310, 60, 235, 720)]))
        return doc

    put("columns.pdf", story([Paragraph(f"Part {i}. {text * 5}", style["BodyText"]) for i in range(1, 14)], columns))

    def form(c):
        for y, line in zip(
            range(780, 0, -22),
            (("Name:", "Anna Berg", "Date:", "2 May 2024"), ("Street:", "Kai 4", "City:", "Kiel"), ("Phone:", "", "Boat:", "Sea Bird")),
        ):
            for x, s in zip((60, 170, 330, 430), line):
                c.drawString(x, y, s)
        for i, s in enumerate((".1", "The first condition of the berth.", ".2", "The second condition.")):
            c.drawString(60, 690 - 18 * i, s)

    put("form.pdf", pdf(form))

    def numbered(c):
        for i, s in enumerate((".1", "The intent of the call.", ".2", "What is known already.")):
            c.drawString(60, 780 - 40 * i, s)

    put("numbered.pdf", pdf(numbered))

    def scripts(c):
        pdfmetrics.registerFont(TTFont("Vera", "Vera.ttf"))
        pdfmetrics.registerFont(UnicodeCIDFont("STSong-Light"))
        pdfmetrics.registerFont(UnicodeCIDFont("HeiseiMin-W3"))
        for y, font, s in (
            (780, "Vera", "Gr\u00fc\u00dfe aus K\u00f6ln \u2014 \u201eZitat\u201c, na\u00efve caf\u00e9, 5 \u20ac"),
            (750, "STSong-Light", "\u4e2d\u6587\u6587\u672c\u63d0\u53d6\u6d4b\u8bd5"),
            (720, "HeiseiMin-W3", "\u65e5\u672c\u8a9e\u306e\u30c6\u30ad\u30b9\u30c8"),
        ):
            c.setFont(font, 12)
            c.drawString(60, y, s)

    put("scripts.pdf", pdf(scripts))

    def turned(c):
        c.setPageRotation(90)
        c.rotate(90)
        c.drawString(100, -100, "A page scanned on its side")
        c.drawString(100, -130, "with a second line")
        c.showPage()
        c.drawString(100, 700, "Upright, with a note at the edge")
        c.rotate(90)
        c.drawString(300, -30, "Note")

    put("turned.pdf", pdf(turned))
    put("owner.pdf", pdf(lambda c: c.drawString(60, 780, "Opens without a password"), encrypt=pdfencrypt.StandardEncryption("", "owner")))
    put("locked.pdf", pdf(lambda c: c.drawString(60, 780, "Secret"), encrypt=pdfencrypt.StandardEncryption("user", "owner")))
    put("scan.pdf", pdf(lambda c: c.rect(60, 700, 100, 50)))
    put("damaged.pdf", b"%PDF-1.4\n%\xe2\xe3\xcf\xd3\n1 0 obj\n<< /Type /Catalog" + bytes((i * 91 + 7) % 256 for i in range(600)))


def refused() -> None:
    put("random.bin", bytes((i * 37 + 11) % 256 for i in range(3000)))
    put("sound.wav", b"RIFF$\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x80\x3e\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
    put("empty.txt", b"")


def main() -> None:
    OUT.mkdir(parents=True, exist_ok=True)
    texts()
    csvs()
    notebooks()
    htmls()
    feeds()
    archives()
    images()
    workbooks()
    documents()
    slides()
    pdfs()
    refused()


main()
