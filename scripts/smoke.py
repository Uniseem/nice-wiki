import concurrent.futures
import io
import json
import os
import re
import secrets
import time
import urllib.error
import urllib.request
import uuid


base = os.environ.get("NICE_WIKI_SMOKE_URL", "http://127.0.0.1:3123").rstrip("/")
cookie = ""
guest_cookie = ""


def request(path, data=None, *, method=None, authenticated=True, expected=200, decode=True, extra_headers=None):
    selected = cookie if authenticated else guest_cookie
    headers = {"Cookie": selected} if selected else {}
    headers["Origin"] = base
    headers.update(extra_headers or {})
    if isinstance(data, tuple):
        boundary = uuid.uuid4().hex
        name, content = data
        body = (f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{name}"\r\n'
                f"Content-Type: application/octet-stream\r\n\r\n").encode() + content + f"\r\n--{boundary}--\r\n".encode()
        headers["Content-Type"] = "multipart/form-data; boundary=" + boundary
    elif data is not None:
        body = json.dumps(data, ensure_ascii=False).encode()
        headers["Content-Type"] = "application/json"
    else:
        body = None
    try:
        response = urllib.request.urlopen(urllib.request.Request(base + path, data=body, headers=headers, method=method), timeout=30)
    except urllib.error.HTTPError as error:
        response = error
    with response:
        payload = response.read()
        if expected is None:
            return response.code, response.headers, json.loads(payload)
        assert response.code == expected, (path, response.code, payload[:300])
        return json.loads(payload) if decode else payload


def wait_job(job_id, authenticated=True):
    for _ in range(450):
        job = request("/api/runs/" + job_id, authenticated=authenticated)
        if job["status"] == "succeeded":
            return job["result"]
        assert job["status"] not in {"failed", "cancelled"}, job
        time.sleep(0.45)
    raise AssertionError("等待任务超时 " + job_id)


def upload(name, data, expected_body=True):
    source = request("/api/admin/sources", (name, data), expected=202)
    result = wait_job(source["jobId"])
    assert bool(result["chunks"]) == expected_body, (name, result)
    print("已处理", name, result["status"], flush=True)
    return source, result


def wiki_change(instruction, source_ids=None, headers=None):
    body = {"instruction": instruction}
    if source_ids:
        body["sourceIds"] = source_ids
    job = request("/api/admin/commands", body, expected=202, extra_headers=headers)
    draft = wait_job(job["jobId"])
    path = "/api/admin/changes/" + draft["changeId"]
    return path, request(path + "/preview")


def mixed_pdf():
    from PIL import Image, ImageDraw, ImageFont
    from pypdf import PdfReader, PdfWriter
    from pypdf.generic import DictionaryObject, NameObject, DecodedStreamObject

    writer = PdfWriter()
    page = writer.add_blank_page(width=612, height=792)
    fields = {NameObject("/Type"): NameObject("/Font"), NameObject("/Subtype"): NameObject("/Type1"),
              NameObject("/BaseFont"): NameObject("/Helvetica")}
    page[NameObject("/Resources")] = DictionaryObject({NameObject("/Font"): DictionaryObject({
        NameObject("/F1"): DictionaryObject(fields),
    })})
    stream = DecodedStreamObject()
    stream.set_data(b"BT /F1 15 Tf 50 710 Td (The Atlas service depends on PostgreSQL.) Tj "
                    b"0 -40 Td (PostgreSQL uses VaultStore for backups.) Tj ET")
    page[NameObject("/Contents")] = writer._add_object(stream)
    image = Image.new("RGB", (900, 270), "white")
    ImageDraw.Draw(image).text((30, 75), "Recovery code 7391", fill="black", font=ImageFont.load_default(size=60))
    photo = io.BytesIO()
    image.save(photo, format="PNG")
    raster = io.BytesIO()
    image.save(raster, format="PDF")
    writer.add_page(PdfReader(io.BytesIO(raster.getvalue())).pages[0])
    document = io.BytesIO()
    writer.write(document)
    return document.getvalue(), photo.getvalue()


def office_files():
    from docx import Document
    from openpyxl import Workbook
    from pptx import Presentation

    word = Document()
    word.add_paragraph("Fable Island has two operational zones.")
    table = word.add_table(rows=3, cols=2)
    table.cell(0, 0).text, table.cell(0, 1).text = "Site", "Zone"
    table.cell(1, 0).merge(table.cell(2, 0)).text = "Fable Island"
    table.cell(1, 1).text, table.cell(2, 1).text = "Harbor", "North"

    sheet = Workbook()
    sheet.active.title = "Capacity"
    sheet.active.append(["Node", "Utilization"])
    sheet.active.append(["Cedar", .125])
    sheet.active["B2"].number_format = "0.0%"
    sheet.create_sheet("Ports").append(["Harbor", 8142])

    slides = Presentation()
    slide = slides.slides.add_slide(slides.slide_layouts[0])
    slide.shapes.title.text = "Fable Island"
    slide.placeholders[1].text = "The launch window is fourteen hours."
    for name, office in (("manual.docx", word), ("capacity.xlsx", sheet), ("brief.pptx", slides)):
        file = io.BytesIO()
        office.save(file)
        yield name, file.getvalue()


if __name__ == "__main__":
    password = secrets.token_urlsafe(18)
    with concurrent.futures.ThreadPoolExecutor(2) as pool:
        results = list(pool.map(lambda _: request("/api/setup", {"password": password}, expected=None), range(2)))
    assert sorted(item[0] for item in results) == [201, 409], "冒烟测试需要一个独立的空数据目录"
    request("/api/session", {"password": "not-the-password"}, expected=401)
    code, headers, _ = request("/api/session", {"password": password}, expected=None)
    assert code == 200 and "HttpOnly" in headers["Set-Cookie"]
    cookie = headers["Set-Cookie"].split(";")[0]
    request("/api/admin/sources", authenticated=False, expected=401)

    pdf, photo = mixed_pdf()
    source, result = upload("atlas.pdf", pdf)
    assert result["status"] == "ready" and result["graphJobId"], result
    wait_job(result["graphJobId"])
    for name, data in office_files():
        upload(name, data)
    upload("scan.png", photo)
    upload("unrecognized.bin", bytes([0, 255, 17, 0, 0, 221]), False)

    qa = request("/api/ask", {"question": "What is the recovery code on the PDF scan? Cite the scan.",
                              "sourceIds": [source["id"]], "mode": "quick"}, expected=202)
    answer = wait_job(qa["jobId"])["answer"]
    assert "7391" in answer, answer
    home = request("/", decode=False)
    assert '拥抱未来'.encode() in home and '坚守传统'.encode() in home
    conversation_path = "/ask?conversation=" + qa["conversationId"]
    assert b"What is the recovery code" in request(conversation_path, decode=False)
    assert b"What is the recovery code" in request(conversation_path.replace("/ask?", "/?"), decode=False)
    assert b"What is the recovery code" not in request(conversation_path, authenticated=False, decode=False)
    refs = re.findall(r"/citation/([a-f0-9-]+)", answer)
    evidence = [request("/api/citations/" + item)["evidence"] for item in refs]
    assert any("7391" in entry["body"] and any(location.get("page") == 2 for location in entry["locators"])
               for entry in evidence), evidence
    assert b"%PDF-" in request("/api/attachments/" + source["revisionId"], decode=False)[:1024]
    request("/api/citations/" + refs[0], authenticated=False, expected=404)

    deep = request("/api/ask", {"question": "先使用图谱工具检查 Atlas 和 PostgreSQL 的关系，然后查出 PostgreSQL 的备份组件。附原文。",
                                "sourceIds": [source["id"]], "mode": "deep"}, expected=202)
    assert "VaultStore" in wait_job(deep["jobId"])["answer"]
    events = request("/api/runs/" + deep["jobId"] + "/events", decode=False).decode()
    assert "查询知识图谱" in events and '"type":"succeeded"' in events

    instruction = ("读取 atlas.pdf，创建页面“恢复记录”，slug 为 recovery-log，写出验证码并在 citations 引用原始资料，"
                   "在首页增加含该页链接的卡片。页面私有。")
    replay_headers = {"Idempotency-Key": uuid.uuid4().hex}
    path, draft = wiki_change(instruction, [source["id"]], replay_headers)
    assert "7391" in draft["preview"]["pages"][0]["body"] and draft["preview"]["pages"][0]["citations"]
    assert draft["preview"]["config"]["homepage"]
    stale_path, stale = wiki_change("把主题强调色改成 #604080，其他内容保留。")
    version = request(path + "/publish", {"hash": draft["hash"]})["version"]
    assert request(path + "/publish", {"hash": draft["hash"]})["version"] == version
    replay = request("/api/admin/commands", {"instruction": instruction, "sourceIds": [source["id"]]},
                     expected=202, extra_headers=replay_headers)
    assert replay == {"jobId": path.split("/")[-1], "baseId": draft["base"]["id"]}
    request("/api/admin/commands", {"instruction": instruction + " 修改"}, expected=409, extra_headers=replay_headers)
    assert b"7391" in request(path.removeprefix("/api") + "?page=recovery-log", decode=False)
    request(stale_path + "/publish", {"hash": stale["hash"]}, expected=409)
    assert b"7391" in request("/wiki/recovery-log", decode=False)
    assert all(b'name="question"' not in request(path, decode=False) for path in ("/wiki", "/wiki/recovery-log"))
    request("/wiki/recovery-log", authenticated=False, expected=404, decode=False)

    rollback_path, rollback = wiki_change("用 restore_site_version 恢复到 ID 为 initial 的初始站点。")
    assert not rollback["preview"]["pages"]
    request(rollback_path + "/publish", {"hash": rollback["hash"]})
    request("/wiki/recovery-log", expected=404, decode=False)
    source_path = "/api/admin/sources/" + source["id"]
    request(source_path, {"visibility": "public"}, method="PATCH")
    request("/api/citations/" + refs[0], authenticated=False)
    guest_path = None
    if os.environ.get("NICE_WIKI_SMOKE_PUBLIC_ASK") == "1":
        code, headers, guest = request("/api/ask", {"question": "What is the PDF recovery code?", "sourceIds": [source["id"]]},
                                      expected=None, authenticated=False)
        assert code == 202 and "HttpOnly" in headers["Set-Cookie"]
        guest_cookie = headers["Set-Cookie"].split(";")[0]
        assert "7391" in wait_job(guest["jobId"], False)["answer"]
        guest_path = "/api/runs/" + guest["jobId"]
        request(guest_path, authenticated=False, expected=404, extra_headers={"Cookie": ""})
        stream = request(guest_path + "/events", authenticated=False, decode=False)
        assert b'"type":"succeeded"' in stream and b'"type":"tool_result"' in stream and b'"type":"answer"' not in stream
        followup = request("/api/ask", {"question": "What number did you just give me? Reply with that number.",
                                       "conversationId": guest["conversationId"], "sourceIds": [source["id"]]},
                           expected=202, authenticated=False)
        assert followup["conversationId"] == guest["conversationId"] and "7391" in wait_job(followup["jobId"], False)["answer"]
        assert b"What number did you just give me?" in request("/ask?conversation=" + guest["conversationId"], authenticated=False, decode=False)
    request(source_path, {"visibility": "owner"}, method="PATCH")
    request("/api/citations/" + refs[0], authenticated=False, expected=404)
    if guest_path:
        for endpoint in (guest_path, guest_path + "/events"):
            request(endpoint, authenticated=False, expected=404)
    updated = request(source_path, {}, expected=202)
    assert wait_job(updated["jobId"])["chunks"] > 0 and updated["revisionId"] != source["revisionId"]
    request("/api/citations/" + refs[0])
    request(source_path, method="DELETE")
    request("/api/citations/" + refs[0], expected=404)
    print("单用户登录、多格式导入、图谱问答、原文引用、发布冲突和历史恢复通过", flush=True)
