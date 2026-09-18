#!/usr/bin/env python3

import subprocess
import sys
import json
import re
from typing import List, Optional

def expand_nodelist(nodelist_str: str) -> List[str]:
    """将压缩节点列表（如 gpu[035,042]）展开成列表"""
    if not nodelist_str or nodelist_str.strip() in ("(null)", "n/a", "None"):
        return []
    cmd = ["scontrol", "show", "hostname", nodelist_str]
    try:
        r = subprocess.run(cmd, capture_output=True, text=True, check=True)
        return r.stdout.strip().splitlines()
    except subprocess.CalledProcessError:
        return [n.strip() for n in nodelist_str.split(",") if n.strip()]

def get_slurm_job_nodes(job_id: str, cluster: Optional[str] = None) -> List[str]:
    """通过 squeue 获取节点列表，若失败则回退解析 scontrol"""
    # 方法1：squeue - 干净精准
    cmd = ["squeue", "-j", job_id, "-h", "-o", "%N"]
    if cluster:
        cmd += ["-M", cluster]
    try:
        result = subprocess.run(cmd, capture_output=True, text=True, check=True)
        nodelist_str = result.stdout.strip()
        if nodelist_str and nodelist_str != "n/a":
            return expand_nodelist(nodelist_str)
    except subprocess.CalledProcessError:
        pass

    # 方法2：回退 - 用 scontrol 并精确匹配 NodeList=
    cmd2 = ["scontrol", "show", "job", job_id]
    if cluster:
        cmd2 += ["-M", cluster]
    try:
        result2 = subprocess.run(cmd2, capture_output=True, text=True, check=True)
        # 使用词边界避免匹配到 ReqNodeList/ExcNodeList
        match = re.search(r'\bNodeList=(\S+)', result2.stdout)
        if match:
            nodelist_str = match.group(1)
            return expand_nodelist(nodelist_str)
    except Exception:
        pass

    return []

def safe_output(job_id, nodes, slot, error):
    """防御性输出：确保 nodes 始终为 JSON 数组类型，兼容 Go 端 []string 解析"""
    if not isinstance(nodes, list):
        nodes = []
    print(json.dumps({
        'job_id': job_id or '',
        'nodes': nodes,
        'slot': slot or '',
        'error': str(error) if error else ''
    }))


if __name__ == '__main__':
    try:
        try:
            job_id = sys.argv[1]
            cluster = sys.argv[2] if len(sys.argv) > 2 else None

            nodes = get_slurm_job_nodes(job_id, cluster)

            safe_output(job_id, nodes, '', '')

        except Exception as e:
            job_id = sys.argv[1] if len(sys.argv) > 1 else ''
            safe_output(job_id, [], '', str(e))

    except Exception as fatal:
        # 终极兜底：确保无论如何都输出合法 JSON
        print(json.dumps({
            'job_id': '',
            'nodes': [],
            'slot': '',
            'error': 'fatal: ' + str(fatal)
        }))