#!/usr/bin/env python3
"""
从 docs/pet-creation-guide/ 中的真实过程资产与报告确定性生成 data.js，
供 index.html 在 file:// 协议下同步挂载 window.PET_GUIDE_DATA（零 fetch / 零 CORS 依赖）。
"""

from __future__ import annotations

import json
import os
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent


def read_json(rel: str):
    return json.loads((ROOT / rel).read_text(encoding="utf-8"))


def file_size(rel: str) -> int:
    return (ROOT / rel).stat().st_size


def extract_snippet(rel: str, start_line: int, end_line: int) -> str:
    lines = (ROOT / rel).read_text(encoding="utf-8").splitlines()
    return "\n".join(lines[start_line - 1 : end_line])


def main() -> None:
    log = read_json("log.json")
    orig_pet_text = (ROOT / "assets/00-original/pet.json").read_text(encoding="utf-8").strip()
    orig_pet = json.loads(orig_pet_text)
    orig_metrics = read_json("assets/00-original/ref-frames/original-metrics.json")
    final_pet = read_json("assets/final/pet.json")
    keying_stats = read_json("assets/03-phase2/keying-stats.json")

    # 校验并增强 steps：为已采纳条目关联真实存在的同布局 keyedImage（供滑块零变形对比）
    steps_out = []
    total_attempts = 0
    total_rejected = 0
    for step in log.get("steps", []):
        s = dict(step)
        atts_out = []
        for att in step.get("attempts", []):
            a = dict(att)
            total_attempts += 1
            if a.get("status") == "rejected":
                total_rejected += 1
            cmp_path = a.get("compareImage")
            if cmp_path and a.get("status") == "accepted":
                cand = cmp_path.replace("/compare/", "/keyed/").replace("-compare.png", "-keyed.png")
                if (ROOT / cand).exists():
                    a["keyedImage"] = cand
            # 校验关键图片路径存在
            for k in ("rawImage", "processedImage", "compareImage", "keyedImage"):
                p = a.get(k)
                if p and not (ROOT / p).exists():
                    raise SystemExit(f"Dead link in {s.get('stepId')}: {k}={p}")
            atts_out.append(a)
        for r in s.get("references", []):
            if not (ROOT / r).exists():
                raise SystemExit(f"Dead reference in {s.get('stepId')}: {r}")
        s["attempts"] = atts_out
        steps_out.append(s)

    # 原始参考帧列表（真实存在）
    orig_ref_frames = []
    for fname, label in [
        ("idle-0.png", "idle[0] 正面站姿"),
        ("running-right-0.png", "running-right[0] 朝右奔跑"),
        ("running-right-2.png", "running-right[2] 奔跑跨步"),
        ("running-left-0.png", "running-left[0] 原生左向"),
        ("waving-1.png", "waving[1] 挥手打招呼"),
        ("jumping-2.png", "jumping[2] 跳跃滞空"),
    ]:
        rel = f"assets/00-original/ref-frames/{fname}"
        if (ROOT / rel).exists():
            orig_ref_frames.append({"path": rel, "label": label})

    # 4 张 Contact Sheet 摘要
    contact_sheets = []
    cs_defs = [
        ("phase1", "Phase 1 首批 4 样本 QA 表", "assets/02-phase1-sample/contact-sheet-phase1.png", "assets/02-phase1-sample/contact-sheet-phase1-report.json"),
        ("locomotion", "locomotion 完整 16 行（192×208）", "assets/03-phase2/locomotion/contact-sheet-locomotion.png", "assets/03-phase2/locomotion/contact-sheet-locomotion-report.json"),
        ("social", "social 完整 5 行（192×208）", "assets/03-phase2/social/contact-sheet-social.png", "assets/03-phase2/social/contact-sheet-social-report.json"),
        ("combat", "combat 完整 32 行（256×256 宽格）", "assets/03-phase2/combat/contact-sheet-combat.png", "assets/03-phase2/combat/contact-sheet-combat-report.json"),
    ]
    for cid, title, img_rel, rep_rel in cs_defs:
        rep = read_json(rep_rel)
        rows = rep.get("rows", [])
        contact_sheets.append({
            "id": cid,
            "title": title,
            "imagePath": img_rel,
            "reportPath": rep_rel,
            "imageBytes": file_size(img_rel),
            "frameSize": rep.get("frameSize"),
            "columns": rep.get("columns"),
            "rows": len(rows),
            "frames": sum(r.get("frames", 0) for r in rows),
            "totalBadTransparentRgb": rep.get("totalBadTransparentRgb", 0),
            "totalClippedBorder": rep.get("totalClippedBorder", 0),
            "totalResidualMagenta": rep.get("totalResidualMagenta", 0),
        })

    # 真实体积对比表：行条 RGBA PNG 合计 vs FASTOCTREE 256 色无损精确 WebP
    bundle_meta = log["phase2Status"]["bundleOutput"]
    sheets_size_table = []
    sheet_specs = [
        ("base", "spritesheet.webp", "assets/final/spritesheet.webp", None, "原版零改动"),
        ("locomotion", "sheets/locomotion.webp", "assets/final/sheets/locomotion.webp", "assets/03-phase2/spec-locomotion.json", "FASTOCTREE 256 色 + lossless exact"),
        ("social", "sheets/social.webp", "assets/final/sheets/social.webp", "assets/03-phase2/spec-social.json", "FASTOCTREE 256 色 + lossless exact"),
        ("combat", "sheets/combat.webp", "assets/final/sheets/combat.webp", "assets/03-phase2/spec-combat.json", "FASTOCTREE 256 色 + lossless exact"),
    ]
    total_row_png_bytes = 0
    total_new_webp_bytes = 0
    for sid, bundle_rel, final_rel, spec_rel, strategy in sheet_specs:
        info = bundle_meta["sheets"][sid]
        webp_bytes = file_size(final_rel)
        # 计算该 sheet 在 pet.json 中的实际帧数（仅统计唯一行对应的帧数，避免别名重复计）
        sheet_def = final_pet["sheets"][sid]
        row_png_bytes = None
        ratio = None
        frame_count = 0
        if spec_rel:
            sp = read_json(spec_rel)
            sp_dir = (ROOT / spec_rel).parent
            row_png_bytes = sum((sp_dir / r["path"]).resolve().stat().st_size for r in sp["rows"])
            frame_count = sum(r.get("frames", 0) for r in sp["rows"])
            ratio = round(row_png_bytes / webp_bytes, 2) if webp_bytes > 0 else None
            total_row_png_bytes += row_png_bytes
            total_new_webp_bytes += webp_bytes
        else:
            # base 统计原版 9 行总帧数
            frame_count = sum(v.get("frames", 0) for v in orig_metrics.get("rowStats", {}).values())
        sheets_size_table.append({
            "id": sid,
            "bundlePath": bundle_rel,
            "previewPath": final_rel,
            "size": info["size"],
            "frame": info["frame"],
            "grid": info["grid"],
            "rows": sheet_def["rows"],
            "columns": sheet_def["columns"],
            "fps": sheet_def.get("fps", 8),
            "frames": frame_count,
            "rowPngBytes": row_png_bytes,
            "webpBytes": webp_bytes,
            "bytesPerFrame": round(webp_bytes / frame_count) if frame_count else 0,
            "ratio": ratio,
            "badTransparentRgb": info.get("badTransparentRgb", 0),
            "strategy": strategy,
        })

    # 抠图统计总和
    keying_summary = {
        "trackCount": len(keying_stats),
        "totalHoleRemoved": sum(v.get("holeRemoved", 0) for v in keying_stats.values()),
        "totalDespilled": sum(v.get("despilled", 0) for v in keying_stats.values()),
        "totalSpecksRemoved": sum(v.get("specksRemoved", 0) for v in keying_stats.values()),
        "totalResidualMagenta": sum(v.get("residualMagenta", 0) for v in keying_stats.values()),
    }

    dist_zip_rel = "assets/dist/neko-ojousama-v3.codex-pet"
    final_pet_bytes = file_size("assets/final/pet.json")
    total_embed_bytes = final_pet_bytes + sum(item["webpBytes"] for item in sheets_size_table)

    # 真实源码片段（直接读取 build_sheet.py，确保零杜撰且块结构完整闭合）
    snippets = {
        "magentaScore": extract_snippet("scripts/build_sheet.py", 105, 117),
        "clearTransparentRgb": extract_snippet("scripts/build_sheet.py", 49, 62),
        "packAlign": extract_snippet("scripts/build_sheet.py", 671, 709),
        "quantizeAndWebp": extract_snippet("scripts/build_sheet.py", 748, 759)
        + "\n\n"
        + extract_snippet("scripts/build_sheet.py", 783, 802),
    }

    # 统计原图与阶段来源
    data = {
        "meta": {
            "project": log.get("project", "Neko Ojousama v3"),
            "basePetId": log.get("basePetId", "neko-ojousama"),
            "schemaVersion": log.get("schemaVersion", 3),
            "generatedAt": log.get("generatedAt", "2026-12-31"),
            "onlineGuideUrl": "https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/",
            "repoUrl": "https://github.com/darkstarrd-dev/tinylab",
            "totalSteps": len(steps_out),
            "totalAttempts": total_attempts,
            "totalRejected": total_rejected,
            "phase1Steps": sum(1 for s in steps_out if s.get("phase") == 1),
            "phase2Steps": sum(1 for s in steps_out if s.get("phase") == 2),
            "generationSources": log["phase2Status"]["generationSources"],
        },
        "styleAnchor": log.get("styleAnchor", {}),
        "original": {
            "petJsonText": orig_pet_text,
            "petJson": orig_pet,
            "spritesheetPath": "assets/00-original/spritesheet.webp",
            "spritesheetBytes": file_size("assets/00-original/spritesheet.webp"),
            "metrics": orig_metrics,
            "refCompositePath": "assets/00-original/ref-frames/ref-composite-white.png",
            "refFrames": orig_ref_frames,
            "turnaroundPath": "assets/01-ref/turnaround-ref-raw.png",
        },
        "finalBundle": {
            "distZipPath": dist_zip_rel,
            "distZipBytes": file_size(dist_zip_rel),
            "petJsonBytes": final_pet_bytes,
            "totalEmbedBytes": total_embed_bytes,
            "totalEmbedMiB": round(total_embed_bytes / (1024 * 1024), 2),
            "totalRowPngBytes": total_row_png_bytes,
            "totalNewWebpBytes": total_new_webp_bytes,
            "newSheetsRatio": round(total_row_png_bytes / total_new_webp_bytes, 2) if total_new_webp_bytes else 0,
            "webpStrategy": bundle_meta.get("webpStrategy", ""),
            "sheets": sheets_size_table,
            "animationCount": len(final_pet.get("animations", {})),
            "triggerCount": len(final_pet.get("triggers", {})),
            "skillCount": len(final_pet.get("skills", [])),
        },
        "keyingSummary": keying_summary,
        "contactSheets": contact_sheets,
        "pipelineFixLog": log.get("pipelineFixLog", []),
        "buildPipelineSnippets": snippets,
        "finalPet": final_pet,
        "steps": steps_out,
    }

    out_path = ROOT / "data.js"
    payload = json.dumps(data, ensure_ascii=False, separators=(",", ":"))
    header = "// 自动生成自 scripts/build_guide_data.py（请勿手工编辑）。\n"
    header += "// 将全部真实过程日志与成品 pet.json 同步挂到 window.PET_GUIDE_DATA，确保 file:// 离线零 fetch 可用。\n"
    out_path.write_text(f"{header}window.PET_GUIDE_DATA = {payload};\n", encoding="utf-8")
    print(f"Wrote {out_path.as_posix()} ({out_path.stat().st_size:,} bytes, {len(steps_out)} steps, {total_attempts} attempts, {total_rejected} rejected)")


if __name__ == "__main__":
    main()
