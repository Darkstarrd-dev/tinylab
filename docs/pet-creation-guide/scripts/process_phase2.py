#!/usr/bin/env python3
"""
Phase 2 批量确定性处理脚本（调用 build_sheet.py 核心管线）：
  1) key-split     : 对 48 条新原稿执行色键抠图、生成对比图与单帧切片，并输出 keying-stats.json
  2) pack-qa       : 按校准后的统一头身比打包全部行条、生成 3 张完整 Contact Sheet 与 QA 报告
  3) assemble      : 导出 3 张无损精确 WebP（--palette-colors）到内嵌目录并打包 .codex-pet ZIP
"""

from __future__ import annotations

import argparse
import json
import os
import sys
import zipfile
from pathlib import Path
from typing import Dict, List, Tuple

from PIL import Image

SCRIPT_DIR = Path(__file__).resolve().parent
GUIDE_DIR = SCRIPT_DIR.parent
ASSETS_DIR = GUIDE_DIR / "assets"
P1_ROWS_DIR = ASSETS_DIR / "02-phase1-sample" / "rows"
P2_DIR = ASSETS_DIR / "03-phase2"
EMBED_DIR = GUIDE_DIR.parent.parent / "web" / "static" / "pet" / "builtin" / "neko-ojousama"
DIST_ZIP = ASSETS_DIR / "dist" / "neko-ojousama-v3.codex-pet"

sys.path.insert(0, str(SCRIPT_DIR))
import build_sheet as bs  # noqa: E402

# (sheet, name, expected_frames, cols, rows, anchor)
NEW_TRACKS: List[Tuple[str, str, int, int, int, str]] = [
    # locomotion (14 new/retry; 3 reused from phase1 + 2 already keyed in phase2)
    ("locomotion", "crouch-walk", 6, 3, 2, "bottom"),
    ("locomotion", "aim-right", 4, 2, 2, "bottom"),
    ("locomotion", "aim-up", 4, 2, 2, "bottom"),
    ("locomotion", "aim-diag-up", 4, 2, 2, "bottom"),
    ("locomotion", "walk-down", 6, 3, 2, "bottom"),
    ("locomotion", "walk-up-right", 6, 3, 2, "bottom"),
    ("locomotion", "walk-down-right", 6, 3, 2, "bottom"),
    ("locomotion", "stg-side-up", 4, 2, 2, "center"),
    ("locomotion", "stg-side-down", 4, 2, 2, "center"),
    ("locomotion", "stg-vert-idle", 4, 2, 2, "center"),
    ("locomotion", "stg-vert-left", 4, 2, 2, "center"),
    ("locomotion", "stg-vert-right", 4, 2, 2, "center"),
    ("locomotion", "atk-up", 4, 2, 2, "bottom"),
    ("locomotion", "atk-down", 4, 2, 2, "bottom"),
    # social (5)
    ("social", "talk", 6, 3, 2, "bottom"),
    ("social", "happy", 6, 3, 2, "bottom"),
    ("social", "angry", 6, 3, 2, "bottom"),
    ("social", "shy", 4, 2, 2, "bottom"),
    ("social", "sleep", 4, 2, 2, "bottom"),
    # combat (29)
    ("combat", "fight-idle", 4, 2, 2, "bottom"),
    ("combat", "walk-forward", 6, 3, 2, "bottom"),
    ("combat", "walk-back", 6, 3, 2, "bottom"),
    ("combat", "dash", 4, 2, 2, "bottom"),
    ("combat", "backdash", 4, 2, 2, "bottom"),
    ("combat", "jump-rise", 3, 3, 1, "center"),
    ("combat", "jump-fall", 3, 3, 1, "center"),
    ("combat", "block-high", 2, 2, 1, "bottom"),
    ("combat", "block-low", 2, 2, 1, "bottom"),
    ("combat", "hit-light", 3, 3, 1, "bottom"),
    ("combat", "hit-heavy", 4, 2, 2, "bottom"),
    ("combat", "knockdown", 5, 3, 2, "bottom"),
    ("combat", "wakeup", 4, 2, 2, "bottom"),
    ("combat", "ko", 6, 3, 2, "bottom"),
    ("combat", "atk-lp", 4, 2, 2, "bottom"),
    ("combat", "atk-hp", 6, 3, 2, "bottom"),
    ("combat", "atk-lk", 4, 2, 2, "bottom"),
    ("combat", "atk-hk", 6, 3, 2, "bottom"),
    ("combat", "atk-crouch-lk", 4, 2, 2, "bottom"),
    ("combat", "atk-crouch-hk", 6, 3, 2, "bottom"),
    ("combat", "atk-air-p", 4, 2, 2, "center"),
    ("combat", "atk-air-k", 4, 2, 2, "center"),
    ("combat", "throw-start", 3, 3, 1, "bottom"),
    ("combat", "throw-exec", 6, 3, 2, "bottom"),
    ("combat", "sp-projectile", 6, 3, 2, "bottom"),
    ("combat", "sp-anti-air", 7, 4, 2, "center"),
    ("combat", "sp-rush", 6, 3, 2, "bottom"),
    ("combat", "super-art", 8, 4, 2, "bottom"),
    ("combat", "victory", 6, 3, 2, "bottom"),
]


def cmd_key_split(_args: argparse.Namespace) -> None:
    stats: Dict[str, dict] = {}
    bad_qa: List[dict] = []
    for sheet, name, expected, cols, rows, anchor in NEW_TRACKS:
        sdir = P2_DIR / sheet
        for sub in ("keyed", "compare", "frames", "rows"):
            (sdir / sub).mkdir(parents=True, exist_ok=True)
        raw_path = sdir / "raw" / f"{name}-raw.png"
        if not raw_path.exists():
            raise SystemExit(f"缺失原稿: {raw_path}")
        raw = Image.open(raw_path).convert("RGBA")
        keyed, rep = bs.chroma_key_image(
            raw,
            key_color="auto",
            tol=115.0,
            hole_score=0.30,
            despill=True,
            min_component=24,
            edge_feather=0.30,
        )
        keyed.save(sdir / "keyed" / f"{name}-keyed.png")
        cmp_img = bs.make_before_after_compare(raw, keyed)
        cmp_img.save(sdir / "compare" / f"{name}-compare.png")

        fdir = sdir / "frames" / name
        fdir.mkdir(parents=True, exist_ok=True)
        for old in fdir.glob("frame-*.png"):
            old.unlink()

        w, h = keyed.size
        px_k = keyed.load()
        if rows == 1:
            row_bands = [(0, h)]
        else:
            row_sum = [sum(1 for x in range(w) if px_k[x, y][3] >= 16) for y in range(h)]
            row_bands = []
            prev_y = 0
            for ri in range(1, rows):
                nom = int(round(ri * h / rows))
                lo = max(prev_y + 40, nom - 80)
                hi = min(h - 40, nom + 80)
                best_y = min(range(lo, hi + 1), key=lambda y: (row_sum[y], abs(y - nom)))
                row_bands.append((prev_y, best_y))
                prev_y = best_y
            row_bands.append((prev_y, h))

        frame_sizes: List[List[int]] = []
        idx = 0
        for r_idx, (y0, y1) in enumerate(row_bands):
            band = keyed.crop((0, y0, w, y1))
            spans = bs.detect_column_spans(band, alpha_thresh=16, min_gap=4, min_width=40)
            if rows == 1:
                exp_c = expected
            else:
                remaining = expected - idx
                rem_rows = rows - r_idx
                exp_c = cols if rem_rows > 1 else remaining
            if len(spans) != exp_c:
                # 若自动投影列数不匹配（如分离道具），回退至等宽网格
                cw = w / cols
                spans = [(int(round(c * cw)), int(round((c + 1) * cw))) for c in range(cols)]
            for x0, x1 in spans:
                crop, _ = bs.clean_rgba_image(band.crop((x0, 0, x1, y1 - y0)))
                bb = bs.alpha_bbox(crop, 20)
                if bb is None:
                    continue
                trimmed = crop.crop(bb)
                trimmed.save(fdir / f"frame-{idx:02d}.png")
                frame_sizes.append(list(trimmed.size))
                idx += 1

        res_mag = int(rep["residualMagentaPixels"])
        cleared_rgb = int(rep["clearedTransparentRgb"])
        if idx != expected or res_mag > 0 or cleared_rgb > 0:
            bad_qa.append({
                "sheet": sheet,
                "name": name,
                "frames": f"{idx}/{expected}",
                "residualMagenta": res_mag,
                "clearedRgb": cleared_rgb,
            })
        max_w = max(s[0] for s in frame_sizes) if frame_sizes else 0
        max_h = max(s[1] for s in frame_sizes) if frame_sizes else 0
        stats[f"{sheet}/{name}"] = {
            "expected": expected,
            "actual": idx,
            "anchor": anchor,
            "maxW": max_w,
            "maxH": max_h,
            "frameSizes": frame_sizes,
            "residualMagenta": res_mag,
            "holeRemoved": int(rep["holeRemovedPixels"]),
            "despilled": int(rep["despilledPixels"]),
            "specksRemoved": int(rep["specksRemovedPixels"]),
        }
        print(
            f"{sheet:10s}/{name:16s} f={idx}/{expected} "
            f"max={max_w:3d}x{max_h:3d} resMag={res_mag} "
            f"holes={int(rep['holeRemovedPixels']):4d} specks={int(rep['specksRemovedPixels']):3d}"
        )

    out_path = P2_DIR / "keying-stats.json"
    out_path.write_text(json.dumps(stats, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"--- SUMMARY: processed={len(stats)} warnings={len(bad_qa)} ---")
    for b in bad_qa:
        print("  WARN:", b)


def pack_sheet_rows(
    sheet_key: str,
    fw: int,
    fh: int,
    cols: int,
    row_defs: List[dict],
    pad_side: int = 8,
    pad_bottom: int = 10,
) -> dict:
    sdir = P2_DIR / sheet_key
    (sdir / "rows").mkdir(parents=True, exist_ok=True)
    cs_rows = []
    assemble_rows = []
    pack_metrics = {}
    for r_idx, d in enumerate(row_defs):
        name = d["name"]
        frames_count = d["frames"]
        note = d.get("note", "")
        if "reuseRow" in d:
            row_path = Path(d["reuseRow"])
            rel_path = os.path.relpath(row_path.resolve(), P2_DIR.resolve()).replace("\\", "/")
        else:
            fdir = Path(d.get("framesDir", sdir / "frames" / name))
            frame_paths = [fdir / f"frame-{i:02d}.png" for i in range(frames_count)]
            for fp in frame_paths:
                if not fp.exists():
                    raise SystemExit(f"缺失切片帧: {fp}")
            row_img, rep = bs.pack_frames_to_row(
                frame_paths,
                frame_w=fw,
                frame_h=fh,
                cols=cols,
                target_height=d.get("targetHeight"),
                max_width_pad=d.get("padX", pad_side),
                top_pad=d.get("padTop", 8),
                bottom_pad=d.get("padBottom", pad_bottom),
                anchor=d.get("anchor", "bottom"),
                mirror_horizontal=False,
            )
            row_path = sdir / "rows" / f"{name}.png"
            row_img.save(row_path)
            pack_metrics[name] = rep
            rel_path = row_path.resolve().relative_to(P2_DIR.resolve()).as_posix()

        cs_rows.append({
            "name": name,
            "frames": frames_count,
            "path": rel_path,
            "note": note,
        })
        assemble_rows.append({
            "name": name,
            "row": r_idx,
            "frames": frames_count,
            "path": rel_path,
        })

    cs_img, cs_report = bs.build_contact_sheet(
        rows_spec=cs_rows,
        frame_w=fw,
        frame_h=fh,
        cols=cols,
        base_dir=P2_DIR,
        pad_bottom=pad_bottom,
        pad_side=pad_side,
        scale=1.0,
    )
    cs_out = sdir / f"contact-sheet-{sheet_key}.png"
    cs_img.save(cs_out)
    cs_report["output"] = cs_out.relative_to(GUIDE_DIR).as_posix()
    rep_out = sdir / f"contact-sheet-{sheet_key}-report.json"
    rep_out.write_text(json.dumps(cs_report, ensure_ascii=False, indent=2), encoding="utf-8")

    spec_out = P2_DIR / f"spec-{sheet_key}.json"
    spec_out.write_text(
        json.dumps(
            {
                "frameWidth": fw,
                "frameHeight": fh,
                "columns": cols,
                "rows": assemble_rows,
            },
            ensure_ascii=False,
            indent=2,
        ),
        encoding="utf-8",
    )
    print(
        f"[{sheet_key}] rows={len(row_defs)} size={cols*fw}x{len(row_defs)*fh} "
        f"badRgb={cs_report['totalBadTransparentRgb']} "
        f"clipped={cs_report['totalClippedBorder']} "
        f"resMag={cs_report['totalResidualMagenta']} -> {cs_out.as_posix()}"
    )
    return {"contactReport": cs_report, "packMetrics": pack_metrics}


def default_layout_defs() -> dict:
    """
    三张图集的精确行排布定义：
    - aim-right / crouch-shoot / aim-diag-up 因伸出长阳伞，放入 256×256 combat 宽格保持角色头身比一致；
    - locomotion 16 行 (192×208, 8×16 = 1536×3328)；
    - social 5 行 (192×208, 8×5 = 1536×1040)；
    - combat 32 行 (256×256, 8×32 = 2048×8192)。
    """
    loco_rows = [
        {"name": "crouch", "frames": 4, "reuseRow": str(P1_ROWS_DIR / "crouch.png"), "note": "P1 reused"},
        {"name": "crouch-walk", "frames": 6, "targetHeight": 162, "anchor": "bottom", "note": "low crouch walk"},
        {"name": "aim-up", "frames": 4, "targetHeight": 190, "anchor": "bottom", "padTop": 4, "note": "parasol up"},
        {"name": "aim-diag-down", "frames": 4, "reuseRow": str(P2_DIR / "locomotion" / "rows" / "aim-diag-down.png"), "note": "P2 accepted"},
        {"name": "walk-up", "frames": 6, "reuseRow": str(P1_ROWS_DIR / "walk-up.png"), "note": "P1 reused [0,4,5,1,2,3]"},
        {"name": "walk-down", "frames": 6, "targetHeight": 185, "anchor": "bottom", "note": "pure front"},
        {"name": "walk-up-right", "frames": 6, "targetHeight": 185, "anchor": "bottom", "note": "rear 45 right"},
        {"name": "walk-down-right", "frames": 6, "targetHeight": 185, "anchor": "bottom", "note": "front 45 right"},
        {"name": "stg-side-idle", "frames": 4, "reuseRow": str(P1_ROWS_DIR / "stg-side-idle.png"), "note": "P1 reused"},
        {"name": "stg-side-up", "frames": 4, "targetHeight": 188, "anchor": "center", "padTop": 6, "padBottom": 6, "note": "climb tilt"},
        {"name": "stg-side-down", "frames": 4, "targetHeight": 186, "anchor": "center", "padTop": 6, "padBottom": 6, "note": "dive tilt"},
        {"name": "stg-vert-idle", "frames": 4, "targetHeight": 186, "anchor": "center", "padTop": 6, "padBottom": 6, "note": "strong float remake"},
        {"name": "stg-vert-left", "frames": 4, "targetHeight": 186, "anchor": "center", "padTop": 6, "padBottom": 6, "note": "bank left float"},
        {"name": "stg-vert-right", "frames": 4, "targetHeight": 186, "anchor": "center", "padTop": 6, "padBottom": 6, "note": "bank right float"},
        {"name": "atk-up", "frames": 4, "targetHeight": 190, "anchor": "bottom", "padTop": 4, "note": "back attack"},
        {"name": "atk-down", "frames": 4, "targetHeight": 186, "anchor": "bottom", "padX": 6, "note": "front attack"},
    ]
    social_rows = [
        {"name": "talk", "frames": 6, "targetHeight": 185, "anchor": "bottom", "note": "loop"},
        {"name": "happy", "frames": 6, "targetHeight": 186, "anchor": "bottom", "note": "once->idle"},
        {"name": "angry", "frames": 6, "targetHeight": 185, "anchor": "bottom", "note": "once->idle"},
        {"name": "shy", "frames": 4, "targetHeight": 184, "anchor": "bottom", "note": "once->idle"},
        {"name": "sleep", "frames": 4, "targetHeight": 152, "anchor": "bottom", "note": "seated nap"},
    ]
    combat_rows = [
        {"name": "fight-idle", "frames": 4, "targetHeight": 196, "anchor": "bottom", "note": "shoto stance"},
        {"name": "walk-forward", "frames": 6, "targetHeight": 196, "anchor": "bottom", "note": "advance"},
        {"name": "walk-back", "frames": 6, "targetHeight": 196, "anchor": "bottom", "note": "retreat"},
        {"name": "dash", "frames": 4, "targetHeight": 188, "anchor": "bottom", "note": "sprint right"},
        {"name": "backdash", "frames": 4, "targetHeight": 192, "anchor": "bottom", "note": "evade hop"},
        {"name": "jump-rise", "frames": 3, "targetHeight": 200, "anchor": "center", "padTop": 10, "padBottom": 10, "note": "air rise"},
        {"name": "jump-fall", "frames": 3, "targetHeight": 198, "anchor": "center", "padTop": 10, "padBottom": 10, "note": "air fall"},
        {"name": "block-high", "frames": 2, "targetHeight": 202, "anchor": "bottom", "note": "open parasol"},
        {"name": "block-low", "frames": 2, "targetHeight": 172, "anchor": "bottom", "note": "crouch parasol"},
        {"name": "hit-light", "frames": 3, "targetHeight": 196, "anchor": "bottom", "note": "light stun"},
        {"name": "hit-heavy", "frames": 4, "targetHeight": 196, "anchor": "bottom", "note": "heavy knock"},
        {"name": "knockdown", "frames": 5, "targetHeight": 172, "anchor": "bottom", "padX": 6, "note": "launch->flat"},
        {"name": "wakeup", "frames": 4, "targetHeight": 192, "anchor": "bottom", "note": "rise up"},
        {"name": "ko", "frames": 6, "targetHeight": 178, "anchor": "bottom", "padX": 6, "note": "defeat flat"},
        {"name": "atk-lp", "frames": 4, "targetHeight": 196, "anchor": "bottom", "note": "light thrust"},
        {"name": "atk-hp", "frames": 6, "targetHeight": 206, "anchor": "bottom", "padX": 6, "note": "open sweep"},
        {"name": "atk-lk", "frames": 4, "targetHeight": 196, "anchor": "bottom", "note": "front kick"},
        {"name": "atk-hk", "frames": 6, "targetHeight": 200, "anchor": "bottom", "note": "high kick"},
        {"name": "atk-crouch-lk", "frames": 4, "targetHeight": 176, "anchor": "bottom", "note": "low kick"},
        {"name": "atk-crouch-hk", "frames": 6, "targetHeight": 174, "anchor": "bottom", "padX": 6, "note": "low sweep"},
        {"name": "atk-air-p", "frames": 4, "targetHeight": 200, "anchor": "center", "padTop": 10, "padBottom": 10, "note": "air slash"},
        {"name": "atk-air-k", "frames": 4, "targetHeight": 194, "anchor": "center", "padTop": 10, "padBottom": 10, "note": "air kick"},
        {"name": "throw-start", "frames": 3, "targetHeight": 196, "anchor": "bottom", "note": "grab start"},
        {"name": "throw-exec", "frames": 6, "targetHeight": 212, "anchor": "bottom", "padTop": 6, "note": "parasol toss"},
        {"name": "sp-projectile", "frames": 6, "targetHeight": 198, "anchor": "bottom", "padX": 6, "note": "rose wave"},
        {"name": "sp-anti-air", "frames": 7, "targetHeight": 224, "anchor": "center", "padTop": 6, "padBottom": 6, "note": "rising parasol"},
        {"name": "sp-rush", "frames": 6, "targetHeight": 192, "anchor": "bottom", "padX": 6, "note": "lace lunge"},
        {"name": "super-art", "frames": 8, "targetHeight": 218, "anchor": "bottom", "padTop": 6, "padX": 6, "note": "rose storm"},
        {"name": "victory", "frames": 6, "targetHeight": 196, "anchor": "bottom", "note": "ojousama curtsy"},
        # 横向/斜向长阳伞瞄准轨升级为 256×256 宽格以保持头身比一致
        {"name": "aim-right", "frames": 4, "framesDir": str(P2_DIR / "locomotion" / "frames" / "aim-right"), "targetHeight": 192, "anchor": "bottom", "padX": 6, "note": "wide aim-right"},
        {"name": "crouch-shoot", "frames": 4, "framesDir": str(P2_DIR / "locomotion" / "frames" / "crouch-shoot"), "targetHeight": 168, "anchor": "bottom", "padX": 6, "note": "wide crouch-shoot"},
        {"name": "aim-diag-up", "frames": 4, "framesDir": str(P2_DIR / "locomotion" / "frames" / "aim-diag-up"), "targetHeight": 194, "anchor": "bottom", "padX": 6, "note": "wide aim-diag-up"},
    ]
    return {
        "locomotion": (192, 208, 8, loco_rows, 8, 10),
        "social": (192, 208, 8, social_rows, 8, 10),
        "combat": (256, 256, 8, combat_rows, 6, 10),
    }


def cmd_pack_qa(_args: argparse.Namespace) -> None:
    layouts = default_layout_defs()
    all_pack = {}
    for sk, (fw, fh, cols, rows, ps, pb) in layouts.items():
        all_pack[sk] = pack_sheet_rows(sk, fw, fh, cols, rows, pad_side=ps, pad_bottom=pb)
    (P2_DIR / "pack-qa-summary.json").write_text(json.dumps(all_pack, ensure_ascii=False, indent=2), encoding="utf-8")


def cmd_assemble(args: argparse.Namespace) -> None:
    EMBED_DIR.mkdir(parents=True, exist_ok=True)
    (EMBED_DIR / "sheets").mkdir(parents=True, exist_ok=True)
    # 1. 复制原版 spritesheet.webp（零改动）
    orig_base = ASSETS_DIR / "00-original" / "spritesheet.webp"
    dest_base = EMBED_DIR / "spritesheet.webp"
    dest_base.write_bytes(orig_base.read_bytes())

    # 2. 按 spec-*.json 拼装 3 张无损精确 WebP
    palette = int(args.palette_colors)
    reports = {}
    for sk in ("locomotion", "social", "combat"):
        spec_path = P2_DIR / f"spec-{sk}.json"
        spec = json.loads(spec_path.read_text(encoding="utf-8"))
        fw, fh, cols = int(spec["frameWidth"]), int(spec["frameHeight"]), int(spec["columns"])
        rows_def = spec["rows"]
        sheet = Image.new("RGBA", (cols * fw, len(rows_def) * fh), (0, 0, 0, 0))
        for r_idx, entry in enumerate(rows_def):
            row_img, _ = bs.clean_rgba_image(Image.open(P2_DIR / entry["path"]))
            if row_img.height != fh or row_img.width > cols * fw:
                raise SystemExit(f"行尺寸错误: {sk}/{entry['name']} {row_img.size}")
            sheet.alpha_composite(row_img, (0, r_idx * fh))
        bs.clear_transparent_rgb(sheet)
        if palette > 0:
            sheet = bs.quantize_palette_rgba(sheet, palette)
            bs.clear_transparent_rgb(sheet)
        out = EMBED_DIR / "sheets" / f"{sk}.webp"
        sheet.save(out, format="WEBP", lossless=True, exact=True, method=6)
        # 回读核验
        dec = Image.open(out).convert("RGBA")
        px = dec.load()
        bad = 0
        for yy in range(dec.height):
            for xx in range(dec.width):
                r, g, b, a = px[xx, yy]
                if a == 0 and (r or g or b):
                    bad += 1
        sz = out.stat().st_size
        reports[sk] = {"size": list(dec.size), "bytes": sz, "badTransparentRgb": bad, "paletteColors": palette}
        print(f"Exported {sk}.webp: {dec.size} {sz:,} bytes ({sz/1024:.1f} KiB) badRgb={bad}")
        if bad != 0:
            raise SystemExit(f"{sk}.webp 解码后出现非零透明 RGB 残影: {bad}")

    total = dest_base.stat().st_size + sum(r["bytes"] for r in reports.values())
    m_path = EMBED_DIR / "pet.json"
    if m_path.exists():
        total += m_path.stat().st_size
    print(f"Total bundle bytes (incl. base + pet.json if present): {total:,} ({total / (1024*1024):.2f} MiB)")

    if args.zip and m_path.exists():
        DIST_ZIP.parent.mkdir(parents=True, exist_ok=True)
        with zipfile.ZipFile(DIST_ZIP, "w", compression=zipfile.ZIP_STORED) as zf:
            zf.write(m_path, "pet.json")
            zf.write(dest_base, "spritesheet.webp")
            for sk in ("locomotion", "social", "combat"):
                zf.write(EMBED_DIR / "sheets" / f"{sk}.webp", f"sheets/{sk}.webp")
        print(f"Packaged ZIP: {DIST_ZIP.as_posix()} ({DIST_ZIP.stat().st_size:,} bytes)")


def main() -> None:
    p = argparse.ArgumentParser()
    sub = p.add_subparsers(dest="cmd", required=True)
    sub.add_parser("key-split").set_defaults(func=cmd_key_split)
    sub.add_parser("pack-qa").set_defaults(func=cmd_pack_qa)
    pa = sub.add_parser("assemble")
    pa.add_argument("--palette-colors", type=int, default=256)
    pa.add_argument("--zip", action="store_true")
    pa.set_defaults(func=cmd_assemble)
    args = p.parse_args()
    args.func(args)


if __name__ == "__main__":
    main()
