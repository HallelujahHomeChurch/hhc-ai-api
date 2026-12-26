"""Offline only. Compile reviewed rules and non-identifying routing hints, never raw paths."""
from collections import Counter
from pathlib import Path
import hashlib
import json
import sys

TOPICS = """週報 主日 兒童 青年 營會 海報 敬拜 主日學 行政 會議 事工 詩歌 影片 照片 宣教 聖誕 講道 講章 特會 禱告 詩班 影音 小組 文字 裝備 受洗 培訓 代禱 讀經 年會 排班 研習 門訓 樂譜 寒假 暑假 出版 見證 教案
海內外 團契 牧養 詩本 牧師 投影片 福音 餐會 迎新 聚會 報名 場地 錄音 錄影 直播 同工 主日崇拜 感恩節 復活節 夏令營 冬令營 歌詞 文宣 教材 退修會 讀書會 崇拜 兒主 短宣 活動 婚禮 兒童節 社區 通訊 訓練 簡報 手冊 講義 招生 期刊 報表 奉獻 預算 決算 家庭 音樂 表單 會議紀錄 行事曆""".split()


def compile_guide(index, general, nas):
    roots = sorted('/'+s['root'] for s in index['summary'])
    require(len(set(roots)) == len(roots) == 12)
    require(hashlib.sha256('\n'.join(roots).encode()).hexdigest() == 'e754b8042d06f3d73f9a50a87f5e8799a6d1e4113c8a1ee9de0f53771cc3e6de')
    paths = sorted(d['path'] for d in index['directories'])
    require(len(set(paths)) == len(paths) == 729)
    require(hashlib.sha256(compact(paths).encode()).hexdigest() == '17e154876f243eea308ca11c3a2ba82ff3ecf507edf850b837055b55b1840e92')
    return build(roots, paths, general, nas)


def require(ok):
    if not ok:
        raise ValueError('invalid inventory or policy')


def compact(value):
    return json.dumps(value, ensure_ascii=False, separators=(',', ':'))


def build(roots, paths, general, nas):
    for value in (general, nas):
        require(value.strip() and len(value.encode()) <= 12000 and '\x00' not in value)
    hits = {topic: Counter() for topic in TOPICS}
    for path in paths:
        parts = path.split('/')
        require(len(parts) in (3, 4) and not parts[0] and '/'+parts[1] in roots)
        for topic in TOPICS:
            if topic in parts[-1].replace('周報', '週報'):
                hits[topic][roots.index('/'+parts[1])] += 1
    hints = {key: [i for i, _ in counts.most_common()] for key, counts in hits.items() if counts}
    require(bool(hints))
    return compact(dict(globalRules=general, nasRules=nas, hints=hints))


if __name__ == '__main__':
    directory = Path(sys.argv[1])
    guide = compile_guide(json.loads((directory/'NAS唯讀盤點/NAS-目錄索引.json').read_bytes()),
                          (directory/'草稿/AGENTS.md').read_text(),
                          (directory/'草稿/NAS/AGENTS.md').read_text())
    digest = hashlib.sha256(guide.encode()).hexdigest()
    print('review digest', digest, 'topics', len(json.loads(guide)['hints']), 'bytes', len(guide.encode()))
