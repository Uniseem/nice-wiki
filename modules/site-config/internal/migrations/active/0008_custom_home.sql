-- 站长上传的自定义首页：整页 HTML 一份，入口按钮由站长自己写（链接到 /docs 和 /ask）。
CREATE TABLE custom_home (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    file_name   TEXT NOT NULL,
    html        TEXT NOT NULL,
    sha256      TEXT NOT NULL,
    fallback    INTEGER NOT NULL DEFAULT 1,
    uploaded_at TEXT NOT NULL
);
