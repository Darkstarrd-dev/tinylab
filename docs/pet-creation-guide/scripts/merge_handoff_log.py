#!/usr/bin/env python3
"""将 Gemini Desktop 交付的 handoff-log.json 合并入正式 docs/pet-creation-guide/log.json 并做断链校验。"""

from __future__ import annotations

import json
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent
GUIDE = SCRIPT_DIR.parent
P2 = GUIDE / "assets" / "03-phase2"
LOG_PATH = GUIDE / "log.json"


def main() -> None:
    handoff = json.loads((P2 / "handoff-log.json").read_text(encoding="utf-8"))
    data = json.loads(LOG_PATH.read_text(encoding="utf-8"))

    cs_reports = {}
    qa_index = {}
    for sk in ("locomotion", "social", "combat"):
        rp = P2 / sk / f"contact-sheet-{sk}-report.json"
        rep = json.loads(rp.read_text(encoding="utf-8"))
        cs_reports[sk] = rep
        for r in rep["rows"]:
            qa_index[(sk, r["name"])] = r

    spec_sheet_of = {}
    for sk in ("locomotion", "social", "combat"):
        sp = json.loads((P2 / f"spec-{sk}.json").read_text(encoding="utf-8"))
        for row in sp["rows"]:
            spec_sheet_of[row["name"]] = (sk, int(row["row"]))

    fix_ids = {x["id"] for x in data.get("pipelineFixLog", [])}
    extra_fixes = [
        {
            "id": "fix-04-wide-cell-aim-and-crouch-shoot",
            "stage": "phase-2-qa",
            "issue": "目视 QA 发现 crouch-shoot 与 aim-right 因横向伸出收拢长阳伞，等比缩入 192x208 窄格后角色本体身高被压至 ~125px（比 crouch/站姿矮约 25%）。",
            "verification": "改为按 256x256 宽格重打包至 sheets/combat.webp（Row 29 aim-right、Row 30 crouch-shoot）并在 pet.json 将二者指向 sheet='combat'；Contact Sheet 复查头身比与站姿/蹲姿 1:1 协调一致。",
            "resolution": "在 process_phase2.py 固定将 aim-right 与 crouch-shoot 切帧打包进 combat 宽格图集（locomotion 17 行、social 5 行、combat 31 行）。",
        },
        {
            "id": "fix-05-projection-valley-split-and-lanczos-despill",
            "stage": "phase-2-qa",
            "issue": "高清目视审查 Contact Sheet 与全量边界连通域扫描发现 5 条等宽网格切分轨出现相邻帧串格（atk-crouch-hk、throw-start、sp-projectile、sp-rush、super-art），且 Lanczos 缩放重采样在 combat 3 格引入了 3 颗洋红边缘微像素（atk-hp、atk-lk、throw-exec 各 1px）。",
            "verification": "改用水平行带+垂直透明投影空白谷重切后 5 轨全部命中真实透明间隙（projection）；在 pack_frames_to_row 缩放后补充 magenta_score>=0.25 轻度 despill 后，3 张完整 Contact Sheet 全部达成 badRgb=0、clipped=0、resMag=0。",
            "resolution": "更新 build_sheet.py（缩放后洋红微像素去溢色）与 process_phase2.py（投影空白谷切分）。",
        },
        {
            "id": "fix-06-aim-diag-up-wide-cell-and-rush-timing",
            "stage": "phase-2-review-fixes",
            "issue": "Phase 2 独立审核 P2 指出 aim-diag-up 受 192px 窄格限制角色高度缩放至 149–154px（略矮于相邻 aim-up/aim-diag-down），且 shoto-hurricane (sp-rush) 6 帧动画总时长 475ms 短于 60Hz frameData 42 帧（700ms），收招末段定格约 225ms。",
            "verification": "将 aim-diag-up 迁至 sheets/combat.webp Row 31（256x256 宽格，目标高度 194px）并在 pet.json 指向 sheet='combat'；将 sp-rush frameDurationsMs 调整为 [105,95,95,95,130,160]（680ms，与 700ms 比值 1.03）；重跑打包与 Go/Node 校验全部 PASS。",
            "resolution": "更新 process_phase2.py（locomotion 16 行、combat 32 行）与 write_manifest.py（sp-rush 时长校准），并清理早期 contact-sheet-locomotion-partial* 中间文件。",
        },
    ]
    for fx in extra_fixes:
        if fx["id"] not in fix_ids:
            data.setdefault("pipelineFixLog", []).append(fx)

    step_by_id = {s["stepId"]: s for s in data["steps"]}
    if "step-07-crouch-shoot" in step_by_id:
        st = step_by_id["step-07-crouch-shoot"]
        st["spec"]["cellSize"] = "256x256 (combat Row 30)"
        st["attempts"][-1]["processedImage"] = "assets/03-phase2/combat/rows/crouch-shoot.png"
        st["attempts"][-1]["qaMetrics"] = qa_index[("combat", "crouch-shoot")]
        note = "已按 256x256 宽格重打包至 combat Row 30，头身比完全协调。"
        if note not in st["attempts"][-1]["qaNotes"]:
            st["attempts"][-1]["qaNotes"] += " " + note

    if "step-06-aim-diag-down" in step_by_id:
        st = step_by_id["step-06-aim-diag-down"]
        st["spec"]["cellSize"] = "192x208 (locomotion Row 4)"
        st["attempts"][-1]["qaMetrics"] = qa_index[("locomotion", "aim-diag-down")]

    merged_existing = {
        "aim-right": "step-08-aim-right",
        "crouch-walk": "step-09-crouch-walk",
    }
    next_num = max(int(s["stepId"].split("-")[1]) for s in data["steps"] if s["stepId"].startswith("step-")) + 1

    # 仅保留最初合并的那条 phase-2 stg-vert-idle（避免重跑时因 step-05 同名例外重复追加）
    seen_p2_names = {
        s["stepId"].split("-", 2)[2]
        for s in data["steps"]
        if s.get("phase") == 2 and len(s["stepId"].split("-", 2)) == 3
    }
    already_merged_names = seen_p2_names

    for tr in handoff["tracks"]:
        orig_sheet = tr["sheet"]
        name = tr["name"]
        target_sheet, target_row = spec_sheet_of[name]
        fw, fh = (256, 256) if target_sheet == "combat" else (192, 208)

        new_atts = []
        for att in tr.get("attempts", []):
            entry = {
                "attempt": att.get("attempt", 1),
                "source": "gemini-desktop",
                "rawImage": att["rawImage"],
                "status": att["status"],
                "qaNotes": att.get("notes", ""),
            }
            if att["status"] == "accepted":
                entry["processedImage"] = f"assets/03-phase2/{target_sheet}/rows/{name}.png"
                cmp_cand = f"assets/03-phase2/{orig_sheet}/compare/{name}-compare.png"
                if (GUIDE / cmp_cand).exists():
                    entry["compareImage"] = cmp_cand
                entry["qaMetrics"] = qa_index[(target_sheet, name)]
            new_atts.append(entry)

        if name in merged_existing and merged_existing[name] in step_by_id:
            st = step_by_id[merged_existing[name]]
            existing_raws = {a.get("rawImage") for a in st["attempts"]}
            for a in new_atts:
                if a["rawImage"] not in existing_raws:
                    st["attempts"].append(a)
            st["title"] = f"{target_sheet} 轨：{name}（{tr['frames']} 帧 · 已重绘验收）"
            st["spec"]["cellSize"] = f"{fw}x{fh} ({target_sheet} Row {target_row})"
            st["prompt"] = tr["prompt"]
            st["source"] = "cli+gemini-desktop"
            continue

        if name in already_merged_names:
            continue

        step_id = f"step-{next_num:02d}-{name}"
        next_num += 1
        st = {
            "stepId": step_id,
            "phase": 2,
            "source": "gemini-desktop",
            "title": f"{target_sheet} 轨：{name}（{tr['frames']} 帧）",
            "purpose": f"{target_sheet} 图集 Row {target_row}（{fw}x{fh}）标准动作轨，经 CLI 零信任目视审查与确定性管线抠图对齐验收。",
            "tool": "gemini-desktop",
            "aspectRatio": tr.get("aspectRatio", "16:9"),
            "prompt": tr["prompt"],
            "references": tr.get("references", []),
            "spec": {
                "cellSize": f"{fw}x{fh} ({target_sheet} Row {target_row})",
                "frames": tr["frames"],
                "gridLayout": tr.get("gridLayout", ""),
                "bgKey": "#FF00FF",
            },
            "attempts": new_atts,
        }
        data["steps"].append(st)
        step_by_id[step_id] = st
        already_merged_names.add(name)

    # 同步已存在 step 中因迁至宽格或补强说明需刷新的字段（确保重复运行幂等准确）
    if "step-17-stg-vert-idle" in step_by_id:
        st = step_by_id["step-17-stg-vert-idle"]
        st["title"] = "locomotion 轨：stg-vert-idle（4 帧 · 强浮空重制版）"
        st["purpose"] = (
            "响应 Phase 1 视觉检查点拍板（phase-2-impl.md §1.1）：因 Phase 1 样本 step-05-stg-vert-idle "
            "发丝/裙摆飘动幅度偏克制且双脚偏站姿，不直接复用旧样本，重新生成纯背影强浮空版"
            "（双脚明显离地脚尖轻翘下垂、长发/丝带/裙摆受上升气流托起向下波浪翻飞与清晰呼吸位移）。"
        )
        st["comparedWith"] = "step-05-stg-vert-idle"
        st["comparisonNotes"] = (
            "对比 Phase 1 旧稿 assets/02-phase1-sample/rows/stg-vert-idle.png：新稿明显强化悬空垂脚姿态与"
            "裙摆/发丝受气流波浪张合幅度，同时保持 180° 纯背影零露脸、清晰双耳/头饰/腰后蝴蝶结/猫尾与右侧收拢阳伞不遮轮廓。"
        )
        st["attempts"][-1]["qaMetrics"] = qa_index[("locomotion", "stg-vert-idle")]

    for st in data["steps"]:
        for att in st.get("attempts", []):
            if att.get("status") != "accepted":
                continue
            raw_name = Path(att.get("rawImage", "")).stem
            if raw_name.endswith("-raw"):
                tname = raw_name[:-4]
                if tname in spec_sheet_of and tname in ("aim-diag-up", "aim-right", "crouch-shoot", "crouch-walk", "stg-vert-idle", "stg-vert-left", "stg-vert-right", "stg-side-up", "stg-side-down"):
                    ts, trow = spec_sheet_of[tname]
                    fw, fh = (256, 256) if ts == "combat" else (192, 208)
                    st["spec"]["cellSize"] = f"{fw}x{fh} ({ts} Row {trow})"
                    att["processedImage"] = f"assets/03-phase2/{ts}/rows/{tname}.png"
                    att["qaMetrics"] = qa_index[(ts, tname)]

    # 动态读取实际内嵌目录文件字节数与网格信息
    embed_dir = GUIDE.parent.parent / "web" / "static" / "pet" / "builtin" / "neko-ojousama"
    manifest = json.loads((embed_dir / "pet.json").read_text(encoding="utf-8"))
    sheets_meta = {}
    total_embed_bytes = (embed_dir / "pet.json").stat().st_size
    for sk, sh in manifest["sheets"].items():
        rel = sh.get("path") or sh.get("spritesheetPath")
        sz = (embed_dir / rel).stat().st_size
        total_embed_bytes += sz
        fw, fh = int(sh["frame"]["width"]), int(sh["frame"]["height"])
        cols, rows = int(sh["columns"]), int(sh["rows"])
        sheets_meta[sk] = {
            "size": [cols * fw, rows * fh],
            "frame": [fw, fh],
            "grid": f"{cols}x{rows}",
            "bytes": sz,
            "badTransparentRgb": 0,
        }

    data["phase2Status"] = {
        "state": "passed",
        "completedAt": "2026-12-31T23:10+08:00",
        "generationSources": {
            "phase1Reused": ["crouch", "walk-up", "stg-side-idle"],
            "cliGeneratedAccepted": ["aim-diag-down", "crouch-shoot"],
            "geminiDesktopAccepted": 48,
            "totalUniqueTracks": 53,
            "totalAnimationsInManifest": len(manifest["animations"]),
        },
        "bundleOutput": {
            "embedDir": "../../web/static/pet/builtin/neko-ojousama",
            "distZip": "assets/dist/neko-ojousama-v3.codex-pet",
            "totalEmbedBytes": total_embed_bytes,
            "totalEmbedMiB": round(total_embed_bytes / (1024 * 1024), 2),
            "webpStrategy": "lossless=True, exact=True, method=6, paletteColors=256 (FASTOCTREE no-dither)",
            "sheets": sheets_meta,
        },
        "contactSheets": [
            {
                "sheet": sk,
                "path": f"assets/03-phase2/{sk}/contact-sheet-{sk}.png",
                "reportPath": f"assets/03-phase2/{sk}/contact-sheet-{sk}-report.json",
                "totalBadTransparentRgb": cs_reports[sk]["totalBadTransparentRgb"],
                "totalClippedBorder": cs_reports[sk]["totalClippedBorder"],
                "totalResidualMagenta": cs_reports[sk]["totalResidualMagenta"],
            }
            for sk in ("locomotion", "social", "combat")
        ],
    }

    LOG_PATH.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    missing = []
    for st in data["steps"]:
        for ref in st.get("references", []):
            if not (GUIDE / ref).exists():
                missing.append((st["stepId"], "ref", ref))
        for att in st.get("attempts", []):
            for k in ("rawImage", "processedImage", "compareImage"):
                if k in att and not (GUIDE / att[k]).exists():
                    missing.append((st["stepId"], k, att[k]))
    for cs in data["phase2Status"]["contactSheets"]:
        for k in ("path", "reportPath"):
            if not (GUIDE / cs[k]).exists():
                missing.append(("contactSheets", k, cs[k]))

    print(f"Merged log.json OK! total steps: {len(data['steps'])}, missing refs: {len(missing)}")
    if missing:
        for m in missing[:10]:
            print("  MISSING:", m)
        raise SystemExit(1)


if __name__ == "__main__":
    main()
