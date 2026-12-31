#!/usr/bin/env python3
"""
根据 spec-locomotion.json / spec-social.json / spec-combat.json 与原版 base 9 轨，
生成完整的 schemaVersion: 3 pet.json 至 web/static/pet/builtin/neko-ojousama/pet.json，
并打包无压缩根目录标准 ZIP docs/pet-creation-guide/assets/dist/neko-ojousama-v3.codex-pet。
"""

from __future__ import annotations

import json
import zipfile
from pathlib import Path

SCRIPT_DIR = Path(__file__).resolve().parent
GUIDE_DIR = SCRIPT_DIR.parent
ASSETS_DIR = GUIDE_DIR / "assets"
P2_DIR = ASSETS_DIR / "03-phase2"
EMBED_DIR = GUIDE_DIR.parent.parent / "web" / "static" / "pet" / "builtin" / "neko-ojousama"
DIST_ZIP = ASSETS_DIR / "dist" / "neko-ojousama-v3.codex-pet"


def make_uniform_durs(frames: int, frame_ms: int, final_ms: int | None = None) -> list[int]:
    return [final_ms if (final_ms is not None and i == frames - 1) else frame_ms for i in range(frames)]


# 元数据定义：(loop, next, fps, frameDurationsMs, label, tags)
ANIM_META: dict[str, tuple] = {
    # locomotion (17)
    "crouch": (True, "", 8, [180, 180, 220, 180], "Crouch", ["locomotion", "platformer"]),
    "crouch-walk": (True, "", 8, make_uniform_durs(6, 120), "Crouch Walk", ["locomotion", "run-and-gun"]),
    "aim-up": (True, "", 8, [140, 110, 140, 180], "Aim Up", ["locomotion", "run-and-gun"]),
    "aim-diag-up": (True, "", 8, [140, 110, 140, 180], "Aim Diag Up", ["locomotion", "run-and-gun"]),
    "aim-diag-down": (True, "", 8, [140, 110, 140, 180], "Aim Diag Down", ["locomotion", "run-and-gun"]),
    "walk-up": (True, "", 8, make_uniform_durs(6, 125), "Walk Up", ["locomotion", "arpg"]),
    "walk-down": (True, "", 8, make_uniform_durs(6, 125), "Walk Down", ["locomotion", "arpg"]),
    "walk-up-right": (True, "", 8, make_uniform_durs(6, 125), "Walk Up-Right", ["locomotion", "arpg"]),
    "walk-down-right": (True, "", 8, make_uniform_durs(6, 125), "Walk Down-Right", ["locomotion", "arpg"]),
    "stg-side-idle": (True, "", 8, [150, 150, 150, 150], "Side STG Hover", ["locomotion", "stg"]),
    "stg-side-up": (True, "", 8, [140, 140, 140, 140], "Side STG Climb", ["locomotion", "stg"]),
    "stg-side-down": (True, "", 8, [140, 140, 140, 140], "Side STG Dive", ["locomotion", "stg"]),
    "stg-vert-idle": (True, "", 8, [140, 140, 140, 140], "Vert STG Float", ["locomotion", "stg"]),
    "stg-vert-left": (True, "", 8, [140, 140, 140, 140], "Vert STG Bank Left", ["locomotion", "stg"]),
    "stg-vert-right": (True, "", 8, [140, 140, 140, 140], "Vert STG Bank Right", ["locomotion", "stg"]),
    "atk-up": (False, "idle", 10, [90, 80, 100, 120], "Attack Up", ["locomotion", "arpg", "attack"]),
    "atk-down": (False, "idle", 10, [90, 80, 100, 120], "Attack Down", ["locomotion", "arpg", "attack"]),
    # social (5)
    "talk": (True, "", 8, [160, 140, 160, 160, 140, 180], "Talk", ["social", "dialogue"]),
    "happy": (False, "idle", 8, [120, 140, 140, 180, 160, 160], "Happy", ["social", "mood"]),
    "angry": (False, "idle", 8, [130, 140, 150, 150, 160, 180], "Angry", ["social", "mood"]),
    "shy": (False, "idle", 8, [180, 200, 180, 220], "Shy", ["social", "mood"]),
    "sleep": (True, "", 6, [320, 320, 320, 360], "Sleep", ["social", "idle"]),
    # combat (31 = 29 fighter + wide aim-right & crouch-shoot)
    "fight-idle": (True, "", 8, [160, 140, 160, 180], "Fight Idle", ["combat", "core"]),
    "walk-forward": (True, "", 10, make_uniform_durs(6, 95), "Walk Forward", ["combat", "move"]),
    "walk-back": (True, "", 10, make_uniform_durs(6, 105), "Walk Back", ["combat", "move"]),
    "dash": (True, "", 12, make_uniform_durs(4, 75), "Dash", ["combat", "move"]),
    "backdash": (True, "", 12, make_uniform_durs(4, 80), "Backdash", ["combat", "move"]),
    "jump-rise": (False, "", 12, [70, 90, 110], "Jump Rise", ["combat", "air"]),
    "jump-fall": (False, "", 12, [90, 100, 110], "Jump Fall", ["combat", "air"]),
    "block-high": (True, "", 10, [110, 110], "Block High", ["combat", "guard"]),
    "block-low": (True, "", 10, [110, 110], "Block Low", ["combat", "guard"]),
    "hit-light": (False, "", 12, [70, 90, 90], "Hit Light", ["combat", "hurt"]),
    "hit-heavy": (False, "", 12, [70, 90, 100, 120], "Hit Heavy", ["combat", "hurt"]),
    "knockdown": (False, "", 10, [80, 90, 100, 100, 160], "Knockdown", ["combat", "hurt"]),
    "wakeup": (False, "fight-idle", 10, [110, 100, 90, 110], "Wakeup", ["combat", "hurt"]),
    "ko": (False, "", 8, [120, 120, 140, 140, 180, 260], "KO", ["combat", "hurt"]),
    "atk-lp": (False, "fight-idle", 14, [55, 65, 65, 80], "Light Thrust", ["combat", "attack"]),
    "atk-hp": (False, "fight-idle", 12, [75, 70, 65, 85, 95, 110], "Parasol Sweep", ["combat", "attack"]),
    "atk-lk": (False, "fight-idle", 14, [65, 70, 70, 90], "Graceful Kick", ["combat", "attack"]),
    "atk-hk": (False, "fight-idle", 12, [75, 75, 70, 90, 95, 115], "High Roundhouse", ["combat", "attack"]),
    "atk-crouch-lk": (False, "crouch", 14, [65, 65, 70, 90], "Low Kick", ["combat", "attack"]),
    "atk-crouch-hk": (False, "crouch", 12, [75, 75, 70, 85, 100, 120], "Low Parasol Sweep", ["combat", "attack"]),
    "atk-air-p": (False, "", 12, [75, 85, 85, 110], "Air Parasol Slash", ["combat", "attack", "air"]),
    "atk-air-k": (False, "", 12, [75, 85, 90, 110], "Air Drop Kick", ["combat", "attack", "air"]),
    "throw-start": (False, "", 14, [70, 75, 85], "Throw Start", ["combat", "throw"]),
    "throw-exec": (False, "fight-idle", 12, [80, 75, 75, 85, 95, 110], "Parasol Toss", ["combat", "throw"]),
    "sp-projectile": (False, "fight-idle", 12, [85, 85, 75, 100, 110, 120], "Rose Orb Cast", ["combat", "special"]),
    "sp-anti-air": (False, "fight-idle", 14, [65, 65, 70, 75, 80, 90, 115], "Rising Parasol", ["combat", "special"]),
    "sp-rush": (False, "fight-idle", 14, [105, 95, 95, 95, 130, 160], "Lace Lunge", ["combat", "special"]),
    "super-art": (False, "fight-idle", 12, [110, 100, 95, 90, 85, 90, 110, 140], "Crimson Rose Storm", ["combat", "super"]),
    "victory": (False, "", 8, [140, 140, 180, 220, 160, 260], "Ojousama Curtsy", ["combat", "victory"]),
    "aim-right": (True, "", 8, [140, 110, 140, 180], "Aim Right", ["locomotion", "run-and-gun"]),
    "crouch-shoot": (False, "crouch", 10, [80, 95, 95, 120], "Crouch Shoot", ["locomotion", "run-and-gun"]),
}


def build_manifest() -> dict:
    specs = {}
    for sk in ("locomotion", "social", "combat"):
        specs[sk] = json.loads((P2_DIR / f"spec-{sk}.json").read_text(encoding="utf-8"))

    sheets = {
        "base": {
            "path": "spritesheet.webp",
            "frame": {"width": 192, "height": 208},
            "columns": 8,
            "rows": 9,
            "fps": 8,
        },
        "locomotion": {
            "path": "sheets/locomotion.webp",
            "frame": {"width": 192, "height": 208},
            "columns": int(specs["locomotion"]["columns"]),
            "rows": len(specs["locomotion"]["rows"]),
            "fps": 8,
        },
        "social": {
            "path": "sheets/social.webp",
            "frame": {"width": 192, "height": 208},
            "columns": int(specs["social"]["columns"]),
            "rows": len(specs["social"]["rows"]),
            "fps": 8,
        },
        "combat": {
            "path": "sheets/combat.webp",
            "frame": {"width": 256, "height": 256},
            "columns": int(specs["combat"]["columns"]),
            "rows": len(specs["combat"]["rows"]),
            "fps": 12,
        },
    }

    animations: dict[str, dict] = {
        "idle": {"sheet": "base", "row": 0, "col": 0, "frames": 6, "frameDurationsMs": [1680, 660, 660, 840, 840, 1920], "loop": True, "label": "Idle", "tags": ["core"]},
        "running-right": {"sheet": "base", "row": 1, "col": 0, "frames": 8, "frameDurationsMs": make_uniform_durs(8, 120, 220), "loop": True, "label": "Run Right", "tags": ["core", "move"]},
        "running-left": {"sheet": "base", "row": 2, "col": 0, "frames": 8, "frameDurationsMs": make_uniform_durs(8, 120, 220), "loop": True, "label": "Run Left", "tags": ["core", "move"]},
        "waving": {"sheet": "base", "row": 3, "col": 0, "frames": 4, "frameDurationsMs": make_uniform_durs(4, 140, 280), "loop": False, "next": "idle", "label": "Wave", "tags": ["core", "greet"]},
        "jumping": {"sheet": "base", "row": 4, "col": 0, "frames": 5, "frameDurationsMs": make_uniform_durs(5, 140, 280), "loop": True, "label": "Jump", "tags": ["core", "air"]},
        "failed": {"sheet": "base", "row": 5, "col": 0, "frames": 8, "frameDurationsMs": make_uniform_durs(8, 140, 240), "loop": True, "label": "Failed", "tags": ["core", "status"]},
        "waiting": {"sheet": "base", "row": 6, "col": 0, "frames": 6, "frameDurationsMs": make_uniform_durs(6, 150, 260), "loop": True, "label": "Waiting", "tags": ["core", "status"]},
        "running": {"sheet": "base", "row": 7, "col": 0, "frames": 6, "frameDurationsMs": make_uniform_durs(6, 120, 220), "loop": True, "label": "Working", "tags": ["core", "status"]},
        "review": {"sheet": "base", "row": 8, "col": 0, "frames": 6, "frameDurationsMs": make_uniform_durs(6, 150, 280), "loop": True, "label": "Review", "tags": ["core", "status"]},
    }

    for sk in ("locomotion", "social", "combat"):
        for entry in specs[sk]["rows"]:
            name = entry["name"]
            row = int(entry["row"])
            frames = int(entry["frames"])
            loop, nxt, fps, durs, label, tags = ANIM_META[name]
            assert len(durs) == frames, f"{name}: durations len {len(durs)} != frames {frames}"
            anim: dict = {
                "sheet": sk,
                "row": row,
                "col": 0,
                "frames": frames,
                "fps": fps,
                "frameDurationsMs": durs,
                "loop": loop,
                "label": label,
                "tags": tags,
            }
            if nxt:
                anim["next"] = nxt
            animations[name] = anim

    # 校验所有 next 目标均真实存在
    for name, a in animations.items():
        if "next" in a and a["next"] not in animations:
            raise SystemExit(f"动画 {name} 的 next={a['next']} 不存在")

    # 13 招完整技能表（使用 shoto-* ID 干净覆盖默认 archetype 招式，零重复、全直命中）
    skills = [
        {
            "id": "shoto-lp",
            "name": "Parasol Tap",
            "category": "normal",
            "input": {"motion": "", "buttons": ["LP"], "priority": 10},
            "animation": "atk-lp",
            "frameData": {"startup": 4, "active": 3, "recovery": 8},
            "hit": {"level": "mid", "damage": 40, "chipDamage": 0, "hitstun": 13, "blockstun": 10, "hitstop": 5, "knockback": {"vx": 120, "vy": 0}, "zDepth": 28, "hitbox": {"x": 28, "y": -116, "w": 84, "h": 34}},
            "cancelInto": ["normal", "special", "super"],
            "fx": {"type": "impact", "color": "#f43f5e"},
        },
        {
            "id": "shoto-hp",
            "name": "Lace Parasol Sweep",
            "category": "normal",
            "input": {"motion": "", "buttons": ["HP"], "priority": 12},
            "animation": "atk-hp",
            "frameData": {"startup": 8, "active": 4, "recovery": 16},
            "hit": {"level": "mid", "damage": 88, "chipDamage": 0, "hitstun": 19, "blockstun": 14, "hitstop": 8, "knockback": {"vx": 220, "vy": 0}, "zDepth": 30, "hitbox": {"x": 28, "y": -132, "w": 106, "h": 62}},
            "cancelInto": ["special", "super"],
            "fx": {"type": "slash", "color": "#f43f5e"},
        },
        {
            "id": "shoto-lk",
            "name": "Mary Jane Kick",
            "category": "normal",
            "input": {"motion": "", "buttons": ["LK"], "priority": 10},
            "animation": "atk-lk",
            "frameData": {"startup": 5, "active": 3, "recovery": 9},
            "hit": {"level": "mid", "damage": 42, "chipDamage": 0, "hitstun": 13, "blockstun": 10, "hitstop": 5, "knockback": {"vx": 130, "vy": 0}, "zDepth": 28, "hitbox": {"x": 24, "y": -84, "w": 78, "h": 38}},
            "cancelInto": ["normal", "special", "super"],
            "fx": {"type": "impact", "color": "#fda4af"},
        },
        {
            "id": "shoto-hk",
            "name": "Noble High Kick",
            "category": "normal",
            "input": {"motion": "", "buttons": ["HK"], "priority": 12},
            "animation": "atk-hk",
            "frameData": {"startup": 10, "active": 4, "recovery": 19},
            "hit": {"level": "mid", "damage": 94, "chipDamage": 0, "hitstun": 20, "blockstun": 15, "hitstop": 9, "knockback": {"vx": 250, "vy": 0}, "knockdown": False, "zDepth": 28, "hitbox": {"x": 24, "y": -120, "w": 96, "h": 58}},
            "cancelInto": ["super"],
            "fx": {"type": "impact", "color": "#f43f5e"},
        },
        {
            "id": "shoto-crouch-lk",
            "name": "Dainty Low Kick",
            "category": "normal",
            "crouchOnly": True,
            "input": {"motion": "", "buttons": ["LK"], "priority": 14},
            "animation": "atk-crouch-lk",
            "frameData": {"startup": 5, "active": 3, "recovery": 9},
            "hit": {"level": "low", "damage": 38, "chipDamage": 0, "hitstun": 13, "blockstun": 10, "hitstop": 5, "knockback": {"vx": 120, "vy": 0}, "zDepth": 28, "hitbox": {"x": 22, "y": -44, "w": 82, "h": 36}},
            "cancelInto": ["normal", "special", "super"],
            "fx": {"type": "impact", "color": "#fda4af"},
        },
        {
            "id": "shoto-crouch-hk",
            "name": "Low Parasol Sweep",
            "category": "normal",
            "crouchOnly": True,
            "input": {"motion": "", "buttons": ["HK"], "priority": 15},
            "animation": "atk-crouch-hk",
            "frameData": {"startup": 10, "active": 4, "recovery": 22},
            "hit": {"level": "low", "damage": 90, "chipDamage": 0, "hitstun": 22, "blockstun": 14, "hitstop": 9, "knockback": {"vx": 180, "vy": 210}, "knockdown": True, "zDepth": 28, "hitbox": {"x": 26, "y": -40, "w": 110, "h": 38}},
            "cancelInto": ["super"],
            "fx": {"type": "slash", "color": "#f43f5e"},
        },
        {
            "id": "shoto-air-hp",
            "name": "Air Parasol Slash",
            "category": "normal",
            "airOk": True,
            "airOnly": True,
            "input": {"motion": "", "buttons": ["LP", "HP"], "priority": 13},
            "animation": "atk-air-p",
            "frameData": {"startup": 5, "active": 6, "recovery": 12},
            "hit": {"level": "high", "damage": 70, "chipDamage": 0, "hitstun": 16, "blockstun": 12, "hitstop": 7, "knockback": {"vx": 150, "vy": 0}, "zDepth": 28, "hitbox": {"x": 20, "y": -98, "w": 84, "h": 64}},
            "fx": {"type": "slash", "color": "#fda4af"},
        },
        {
            "id": "shoto-air-hk",
            "name": "Aerial Drop Kick",
            "category": "normal",
            "airOk": True,
            "airOnly": True,
            "input": {"motion": "", "buttons": ["LK", "HK"], "priority": 13},
            "animation": "atk-air-k",
            "frameData": {"startup": 6, "active": 7, "recovery": 12},
            "hit": {"level": "high", "damage": 74, "chipDamage": 0, "hitstun": 17, "blockstun": 13, "hitstop": 7, "knockback": {"vx": 165, "vy": 0}, "zDepth": 28, "hitbox": {"x": 22, "y": -82, "w": 86, "h": 58}},
            "fx": {"type": "impact", "color": "#f43f5e"},
        },
        {
            "id": "shoto-throw",
            "name": "Parasol Toss",
            "category": "throw",
            "input": {"motion": "", "buttons": ["LP+LK"], "priority": 30},
            "animation": "throw-exec",
            "frameData": {"startup": 5, "active": 3, "recovery": 18},
            "hit": {"level": "throw", "damage": 110, "chipDamage": 0, "hitstun": 24, "blockstun": 0, "hitstop": 8, "knockback": {"vx": 290, "vy": 260}, "knockdown": True, "zDepth": 28, "hitbox": {"x": 12, "y": -128, "w": 72, "h": 106}},
            "fx": {"type": "impact", "color": "#fda4af"},
        },
        {
            "id": "shoto-wave",
            "name": "Crimson Rose Orb",
            "category": "special",
            "input": {"motion": "236", "buttons": ["LP", "HP"], "priority": 50},
            "meterGain": {"use": 6, "hit": 12, "block": 4},
            "animation": "sp-projectile",
            "frameData": {"startup": 13, "active": 4, "recovery": 24},
            "hit": {"level": "mid", "damage": 84, "chipDamage": 12, "hitstun": 18, "blockstun": 14, "hitstop": 7, "knockback": {"vx": 235, "vy": 0}, "zDepth": 30},
            "projectile": {"speed": 520, "radius": 26, "spawnOffset": {"x": 62, "y": -96}, "ttlFrames": 95, "hits": 1, "color": "#f43f5e", "style": "rose-orb"},
            "cancelInto": ["super"],
            "fx": {"type": "fire-burst", "color": "#f43f5e"},
        },
        {
            "id": "shoto-rising",
            "name": "Rising Parasol",
            "category": "special",
            "input": {"motion": "623", "buttons": ["LP", "HP"], "priority": 60},
            "meterGain": {"use": 8, "hit": 14, "block": 5},
            "animation": "sp-anti-air",
            "frameData": {"startup": 5, "active": 9, "recovery": 27, "invulnFrames": [1, 8]},
            "movement": {"onFrame": 5, "vx": 130, "vy": 665},
            "hit": {"level": "mid", "damage": 115, "chipDamage": 14, "hitstun": 24, "blockstun": 16, "hitstop": 9, "knockback": {"vx": 210, "vy": 460}, "knockdown": True, "zDepth": 34, "hitbox": {"x": 16, "y": -178, "w": 82, "h": 148}},
            "cancelInto": ["super"],
            "fx": {"type": "uppercut-flame", "color": "#fb7185"},
        },
        {
            "id": "shoto-hurricane",
            "name": "Graceful Lace Lunge",
            "category": "special",
            "input": {"motion": "214", "buttons": ["LK", "HK"], "priority": 52},
            "meterGain": {"use": 7, "hit": 10, "block": 4},
            "animation": "sp-rush",
            "frameData": {"startup": 8, "active": 15, "recovery": 19},
            "movement": {"onFrame": 8, "vx": 380, "vy": 60},
            "multiHit": {"count": 2, "interval": 7},
            "hit": {"level": "mid", "damage": 54, "chipDamage": 8, "hitstun": 18, "blockstun": 13, "hitstop": 6, "knockback": {"vx": 195, "vy": 110}, "zDepth": 32, "hitbox": {"x": 16, "y": -116, "w": 102, "h": 60}},
            "cancelInto": ["super"],
            "fx": {"type": "dash-afterimage", "color": "#fda4af"},
        },
        {
            "id": "shoto-super",
            "name": "Crimson Rose Storm",
            "category": "super",
            "input": {"motion": "236236", "buttons": ["LP", "HP"], "priority": 90},
            "meterCost": 100,
            "animation": "super-art",
            "frameData": {"startup": 8, "active": 12, "recovery": 28, "invulnFrames": [1, 12]},
            "hit": {"level": "mid", "damage": 58, "chipDamage": 10, "hitstun": 28, "blockstun": 20, "hitstop": 9, "knockback": {"vx": 280, "vy": 220}, "knockdown": True, "zDepth": 44},
            "projectile": {"speed": 640, "radius": 42, "spawnOffset": {"x": 68, "y": -100}, "ttlFrames": 105, "hits": 5, "hitCooldown": 6, "color": "#e11d48", "style": "rose-orb"},
            "fx": {"type": "super-flash", "color": "#f43f5e"},
        },
    ]

    manifest = {
        "schemaVersion": 3,
        "id": "neko-ojousama",
        "displayName": "Neko Ojousama",
        "description": "Gothic lolita cat-eared ojousama wielding a lace parasol and crimson rose magic, supporting all 7+1 2D demo modes, social dialogue, and wide-cell combat.",
        "spritesheetPath": "spritesheet.webp",
        "frame": {"width": 192, "height": 208},
        "fps": 8,
        "defaultAnimation": "idle",
        "sheets": sheets,
        "animations": animations,
        "triggers": {
            "hover": ["jumping", "waving"],
            "drag.right": "running-right",
            "drag.left": "running-left",
            "social.talk": "talk",
            "social.happy": ["happy", "waving"],
            "social.angry": ["angry", "failed"],
            "social.shy": ["shy", "waiting"],
            "idle.alt": ["sleep", "idle"],
            "combat.win": ["victory", "happy"],
            "combat.taunt": ["waving", "angry"],
        },
        "locomotion": {
            "supportedModes": [
                "platformer", "run-and-gun", "beat-em-up", "side-stg",
                "arpg-8dir", "vert-stg", "survivor", "iso-tactic",
            ],
            "defaultMode": "platformer",
            "facingPolicies": {
                "platformer": "auto-lr",
                "run-and-gun": "auto-lr",
                "beat-em-up": "lock-lr-on-z",
                "side-stg": "lock-right",
                "arpg-8dir": "8dir",
                "vert-stg": "lock-up",
                "survivor": "aim-lr",
                "iso-tactic": "8dir",
            },
            "symmetricMirror": {
                "horizontalMirrorRightToLeft": True,
                "leftNativeAnimations": ["running-left"],
            },
            "projectileStyle": {
                "color": "#f43f5e",
                "accentColor": "#fda4af",
                "shape": "rose-orb",
            },
        },
        "persona": {
            "defaultName": "Neko Ojousama",
            "systemPrompt": "You are Neko Ojousama, a refined yet slightly tsundere gothic Lolita cat-eared young lady carrying a scalloped lace parasol. Speak politely with noble poise, occasional playful pride, and warm loyalty to your master. Keep replies concise, charming, and helpful.",
            "traits": {
                "liveliness": 0.65,
                "aggression": 0.48,
                "sociability": 0.72,
                "caution": 0.58,
            },
            "catchphrases": [
                "Hmph, I suppose I can lend a paw.",
                "Do mind the lace on my parasol!",
                "Ohohoho! Watch this crimson rose bloom!",
                "Stay close—tea time comes after victory.",
            ],
            "dialogueHooks": {
                "intro": "Shall we begin a graceful sparring match?",
                "victory": "Naturally! A true lady always prevails.",
                "defeat": "M-my lace is ruffled... we shall have a rematch!",
                "greet": "Good day! Have you brought fresh tea leaves?",
            },
        },
        "stats": {
            "maxHp": 1000,
            "maxMeter": 100,
            "meterStocks": 3,
            "walkSpeed": 225,
            "backWalkSpeed": 175,
            "dashSpeed": 470,
            "jumpVelocity": 785,
            "gravity": 2100,
            "weight": 0.96,
            "attackPower": 1.0,
            "defensePower": 1.0,
        },
        "combat": {
            "archetype": "shoto",
            "buttonLayout": "4btn",
            "pushbox": {"w": 56, "h": 120},
            "hurtboxStand": {"x": -34, "y": -146, "w": 68, "h": 146},
            "hurtboxCrouch": {"x": -36, "y": -98, "w": 72, "h": 98},
            "hurtboxAir": {"x": -34, "y": -132, "w": 68, "h": 110},
            "zDepthDefault": 28,
            "aiStyle": {
                "preferRange": "mid",
                "antiAirSkillId": "shoto-rising",
                "projectileSkillId": "shoto-wave",
                "rushSkillId": "shoto-hurricane",
                "superSkillId": "shoto-super",
            },
        },
        "skills": skills,
        "rpg": {
            "role": "spellblade",
            "element": "rose",
            "weapon": "lace-parasol",
            "baseHp": 100,
            "baseMp": 60,
            "baseAtk": 16,
            "baseDef": 12,
            "baseSpd": 15,
        },
    }
    return manifest


def main() -> None:
    manifest = build_manifest()
    EMBED_DIR.mkdir(parents=True, exist_ok=True)
    out = EMBED_DIR / "pet.json"
    raw = json.dumps(manifest, ensure_ascii=False, indent=2) + "\n"
    raw_bytes = raw.encode("utf-8")
    assert len(raw_bytes) <= 256 * 1024, f"pet.json too large: {len(raw_bytes)}"
    assert not raw_bytes.startswith(b"\xef\xbb\xbf"), "BOM forbidden"
    out.write_bytes(raw_bytes)
    print(f"Wrote {out.as_posix()} ({len(raw_bytes):,} bytes, anims={len(manifest['animations'])}, skills={len(manifest['skills'])})")

    # 打包无压缩标准根目录 ZIP (.codex-pet)
    DIST_ZIP.parent.mkdir(parents=True, exist_ok=True)
    files = [
        ("pet.json", out),
        ("spritesheet.webp", EMBED_DIR / "spritesheet.webp"),
        ("sheets/locomotion.webp", EMBED_DIR / "sheets" / "locomotion.webp"),
        ("sheets/social.webp", EMBED_DIR / "sheets" / "social.webp"),
        ("sheets/combat.webp", EMBED_DIR / "sheets" / "combat.webp"),
    ]
    with zipfile.ZipFile(DIST_ZIP, "w", compression=zipfile.ZIP_STORED) as zf:
        for arc, src in files:
            assert src.exists(), f"missing {src}"
            zf.write(src, arc)
    print(f"Packaged {DIST_ZIP.as_posix()} ({DIST_ZIP.stat().st_size:,} bytes, {DIST_ZIP.stat().st_size/(1024*1024):.2f} MiB)")


if __name__ == "__main__":
    main()
