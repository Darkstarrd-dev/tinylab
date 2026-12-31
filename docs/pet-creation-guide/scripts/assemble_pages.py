#!/usr/bin/env python3
"""
组装 GitHub Pages 发布目录（仅复制实际引用资产 + 并行再生被 .gitignore 忽略的 keyed PNG）。

之所以独立成文件而非写在 workflow heredoc 中，是为了在 Linux Python 3.14+
（默认 forkserver）及 Windows（spawn）下都能安全使用 ProcessPoolExecutor 多核并行。
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import sys
import time
from concurrent.futures import ProcessPoolExecutor
from pathlib import Path
from typing import Dict, Set, Tuple

from PIL import Image

SCRIPT_DIR = Path(__file__).resolve().parent
sys.path.insert(0, str(SCRIPT_DIR))
import build_sheet as bs  # noqa: E402

ASSET_EXTS = {".png", ".jpg", ".jpeg", ".webp", ".json", ".codex-pet"}


def regen_one(args: Tuple[str, str, str, str]) -> Tuple[str, int]:
    """从 tracked rawImage 确定性再生单张 keyed PNG。"""
    src_root, dst_root, raw_rel, keyed_rel = args
    raw = Image.open(Path(src_root) / raw_rel).convert("RGBA")
    keyed, _ = bs.chroma_key_image(
        raw,
        key_color="auto",
        tol=115.0,
        hole_score=0.30,
        despill=True,
        min_component=24,
        edge_feather=0.30,
    )
    out = Path(dst_root) / keyed_rel
    out.parent.mkdir(parents=True, exist_ok=True)
    keyed.save(out)
    return keyed_rel, out.stat().st_size


def collect_refs(obj: object, needed: Set[str], keyed_map: Dict[str, str]) -> None:
    if isinstance(obj, dict):
        k_img = obj.get("keyedImage")
        r_img = obj.get("rawImage")
        if isinstance(k_img, str) and isinstance(r_img, str) and k_img and r_img:
            keyed_map[k_img] = r_img
        for v in obj.values():
            collect_refs(v, needed, keyed_map)
    elif isinstance(obj, list):
        for item in obj:
            collect_refs(item, needed, keyed_map)
    elif isinstance(obj, str) and obj.startswith("assets/"):
        if os.path.splitext(obj)[1].lower() in ASSET_EXTS:
            needed.add(obj)


def main() -> None:
    parser = argparse.ArgumentParser(description="组装 GitHub Pages 静态发布目录")
    parser.add_argument("--src", default="docs/pet-creation-guide", help="指南源目录")
    parser.add_argument("--out", default="_site/pet-creation-guide", help="Pages 发布子目录")
    args = parser.parse_args()

    src = Path(args.src).resolve()
    dst = Path(args.out).resolve()
    if dst.exists():
        shutil.rmtree(dst)
    dst.mkdir(parents=True, exist_ok=True)

    # 复制网页入口与离线数据文件
    for fn in ("index.html", "guide.css", "guide.js", "data.js", "log.json"):
        shutil.copy2(src / fn, dst / fn)

    # 复制确定性脚本（跳过 __pycache__ 与字节码）
    shutil.copytree(
        src / "scripts",
        dst / "scripts",
        ignore=shutil.ignore_patterns("__pycache__", "*.pyc"),
    )

    needed: Set[str] = set()
    keyed_map: Dict[str, str] = {}

    data_txt = (src / "data.js").read_text(encoding="utf-8")
    prefix = "window.PET_GUIDE_DATA = "
    json_str = data_txt[data_txt.index(prefix) + len(prefix) :].strip().rstrip(";")
    collect_refs(json.loads(json_str), needed, keyed_map)
    collect_refs(json.loads((src / "log.json").read_text(encoding="utf-8")), needed, keyed_map)

    for sub in ("assets/final", "assets/dist"):
        for fp in (src / sub).rglob("*"):
            if fp.is_file():
                needed.add(fp.relative_to(src).as_posix())

    copied = 0
    copied_bytes = 0
    to_regen = []

    for rel in sorted(needed):
        s = src / rel
        if s.is_file():
            t = dst / rel
            t.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(s, t)
            copied += 1
            copied_bytes += s.stat().st_size
        elif rel in keyed_map and (src / keyed_map[rel]).is_file():
            # 03-phase2/*/keyed/ 被 .gitignore 忽略，由 tracked rawImage 确定性并行再生
            to_regen.append((str(src), str(dst), keyed_map[rel], rel))
        else:
            raise SystemExit(f"Missing referenced asset: {rel}")

    regen_bytes = 0
    t0 = time.time()
    if to_regen:
        workers = max(1, min(os.cpu_count() or 2, 4))
        with ProcessPoolExecutor(max_workers=workers) as ex:
            for _, sz in ex.map(regen_one, to_regen):
                regen_bytes += sz
    elapsed = time.time() - t0
    total_bytes = copied_bytes + regen_bytes

    print(
        f"Copied {copied} tracked assets ({copied_bytes / (1024 * 1024):.2f} MiB), "
        f"regenerated {len(to_regen)} keyed PNGs ({regen_bytes / (1024 * 1024):.2f} MiB) in {elapsed:.1f}s; "
        f"total {total_bytes / (1024 * 1024):.2f} MiB"
    )


if __name__ == "__main__":
    main()
