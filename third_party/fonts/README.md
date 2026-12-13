# 出卷内嵌字体（BIO-011）

出卷分页在导出端浏览器用隐藏 iframe 现场测量。同一个字体名（`"Songti SC","SimSun","Noto Serif CJK SC"`）在不同系统会落到不同的回退字形，字宽变化会改变换行点，进而让同一份卷在不同机器上排出不同页数（BIO-010 部署时「精练14 本机 4 页 / NAS 端 5 页」）。本目录存放随产物分发的开源字体子集，出卷 CSS 把它排在字体栈首位，系统字体只做后备。

## 文件

| 文件 | 说明 |
| --- | --- |
| `BiofolioNotoSerifSC-Regular.woff2` | Noto Serif CJK SC Regular 子集，746,324 B，构建时以 base64 data URI 内联进 `library.html` |
| `glyph-coverage.txt` | 子集字集：GB2312 一级汉字 3,755 个 + ASCII + 中文标点/数学/单位/圈号 + 合成种子题册里的全部字符，共 4,059 个码位 |

## 授权

- 字体：**Noto Serif CJK SC Regular**，Copyright 2014–2021 Adobe (http://www.adobe.com/)，SIL Open Font License 1.1。
- 许可证全文：`third_party/LICENSE-NotoSerifCJK`（OFL 1.1，允许随软件嵌入、子集化、再分发；保留名称 `Noto` 不得用于修改版字体的产品名，本子集仅在 CSS 内以 `Biofolio Noto Serif SC` 作为 `@font-face` 家族别名引用，字体内部名称未改）。
- 上游：<https://github.com/notofonts/noto-cjk>，源文件 `Serif/OTF/SimplifiedChinese/NotoSerifCJKsc-Regular.otf`，24,543,080 B，sha256 `2a2eae2628df83556c54018c41e20fa532c1b862c5256ae8b3f23feb918d12ca`。
- **没有**使用 macOS 自带 Songti.ttc / STHeiti、Windows SimSun 或 Arial Unicode 等商业字体。

## 重建

```sh
pip install fonttools brotli            # 隔离环境安装，不要装进主仓
python3 scripts/build-font-subset.py --font /path/NotoSerifCJKsc-Regular.otf
python3 scripts/build-font-subset.py --check-json /path/seed.json   # 反查种子题册是否缺字
```

`scripts/build-page.py` 会在构建时把 woff2 读成 base64 填进 `frontend/selection-fonts.js` 的 `__BIOFOLIO_FONT_WOFF2_B64__` 占位符；`library.html` 里只保留一份 base64，打印 iframe 的 CSS 在运行时再拼进 `srcdoc`。
