"""Rebuild the embedded OFL font subset used by the student paper exporter (BIO-011).

Source font: Noto Serif CJK SC Regular (SIL Open Font License 1.1), from
https://github.com/notofonts/noto-cjk/raw/main/Serif/OTF/SimplifiedChinese/NotoSerifCJKsc-Regular.otf
sha256 2a2eae2628df83556c54018c41e20fa532c1b862c5256ae8b3f23feb918d12ca (24,543,080 B).

The glyph set lives in third_party/fonts/glyph-coverage.txt: GB2312 一级汉字 (3,755) +
ASCII + CJK punctuation / math / unit / circled-number symbols + every character that
appeared in the synthetic question seeds used for layout regression (38 + 62 questions),
so the subset covers the whole current question bank with no missing glyph.

Usage:
  python3 scripts/build-font-subset.py --font /path/NotoSerifCJKsc-Regular.otf
  python3 scripts/build-font-subset.py --check-json /path/seed-a.json /path/seed-b.json

Requires: pip install fonttools brotli
"""
import argparse
import hashlib
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_COVERAGE = ROOT / 'third_party/fonts/glyph-coverage.txt'
DEFAULT_OUT = ROOT / 'third_party/fonts/BiofolioNotoSerifSC-Regular.woff2'
SOURCE_SHA256 = '2a2eae2628df83556c54018c41e20fa532c1b862c5256ae8b3f23feb918d12ca'
MAX_TARGET_BYTES = 1024 * 1024  # keep the inlined data URI around +1.0 MB


def collect_json_text(paths):
    chars = set()

    def walk(value):
        if isinstance(value, str):
            chars.update(value)
        elif isinstance(value, list):
            for item in value:
                walk(item)
        elif isinstance(value, dict):
            for item in value.values():
                walk(item)

    for path in paths:
        walk(json.loads(Path(path).read_text(encoding='utf-8')))
    return {ch for ch in chars if ch not in '\r\n\t'}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--font', type=Path, help='source NotoSerifCJKsc-Regular.otf')
    parser.add_argument('--coverage', type=Path, default=DEFAULT_COVERAGE)
    parser.add_argument('--out', type=Path, default=DEFAULT_OUT)
    parser.add_argument('--check-json', type=Path, nargs='*', help='report glyph coverage of seed JSON files')
    args = parser.parse_args()

    from fontTools.ttLib import TTFont

    if args.check_json is not None:
        target = args.out if args.out.exists() else DEFAULT_OUT
        cmap = TTFont(str(target)).getBestCmap()
        wanted = collect_json_text(args.check_json)
        missing = sorted(ch for ch in wanted if ord(ch) not in cmap)
        print(f'font: {target} ({target.stat().st_size:,} B)')
        print(f'seed characters: {len(wanted)}; missing glyphs: {len(missing)}')
        if missing:
            print('missing: ' + ''.join(missing))
            return 1
        return 0

    if not args.font:
        parser.error('--font is required unless --check-json is used')
    digest = hashlib.sha256(args.font.read_bytes()).hexdigest()
    if digest != SOURCE_SHA256:
        print(f'source font sha256 mismatch: {digest}', file=sys.stderr)
        print('download the pinned source font from the URL in this file header', file=sys.stderr)
        return 1

    from fontTools import subset

    coverage = args.coverage.read_text(encoding='utf-8')
    source = TTFont(str(args.font))
    source_cmap = source.getBestCmap()
    wanted = sorted({ch for ch in coverage if ch not in '\r\n\t'})
    absent = [ch for ch in wanted if ord(ch) not in source_cmap]
    if absent:
        print(f'dropping {len(absent)} characters the source font has no glyph for: {"".join(absent)}')
        wanted = [ch for ch in wanted if ord(ch) in source_cmap]

    options = subset.Options()
    options.flavor = 'woff2'
    options.layout_features = ['kern', 'liga', 'clig', 'calt']
    options.hinting = False
    options.desubroutinize = True
    font = subset.load_font(str(args.font), options)
    subsetter = subset.Subsetter(options=options)
    subsetter.populate(text=''.join(wanted))
    subsetter.subset(font)
    args.out.parent.mkdir(parents=True, exist_ok=True)
    subset.save_font(font, str(args.out), options)

    out_cmap = TTFont(str(args.out)).getBestCmap()
    missing = [ch for ch in wanted if ord(ch) not in out_cmap]
    size = args.out.stat().st_size
    print(f'coverage glyphs: {len(wanted)}; subset cmap: {len(out_cmap)}; missing: {len(missing)}')
    print(f'wrote {args.out} ({size:,} B, sha256 {hashlib.sha256(args.out.read_bytes()).hexdigest()})')
    if missing:
        print('missing: ' + ''.join(missing), file=sys.stderr)
        return 1
    if size > MAX_TARGET_BYTES:
        print(f'warning: subset is larger than {MAX_TARGET_BYTES:,} B', file=sys.stderr)
    return 0


if __name__ == '__main__':
    sys.exit(main())
