#!/usr/bin/python3

import subprocess
from typing import List, Optional, Dict
import sys
import json

def condor_q_as_dicts(
    pool: str,
    schedd: str,
    constraint: Optional[str] = None,
    attributes: Optional[List[str]] = None,
    delimiter: Optional[str] = None,
) -> List[Dict[str, str]]:
    """
    以字典列表形式返回作业信息，键为属性名。

    内部使用 -autoformat，默认按空白字符分割。
    如属性值本身含空格，请使用格式化自定义分隔符
    （见下方示例），然后自行解析。

    参数
    ----
    constraint : str, 可选
        约束表达式。
    attributes : list of str, 可选
        要输出的属性列表，默认为常用字段：
        ['ClusterId','ProcId','JobStatus','Owner','Cmd']
    delimiter : str, 可选
        字段分隔符，默认为 None（按空白分割）。

    返回
    ----
    list of dict: 作业记录列表。
    """
    if attributes is None:
        attributes = ["ClusterId", "ProcId", "JobStatus", "Owner", "Cmd"]

    cmd = ["condor_q"]
    cmd += ['-pool', pool]
    cmd += ['-name', schedd]
    if constraint:
        cmd += ["-constraint", constraint]
    for attr in attributes:
        cmd += ["-af", attr]

    result = subprocess.run(cmd, capture_output=True, text=True, check=True)
    lines = result.stdout.strip().splitlines()
    records = []
    for line in lines:
        if not line.strip():
            continue
        parts = line.split(delimiter) if delimiter else line.split()
        if len(parts) == len(attributes):
            records.append(dict(zip(attributes, parts)))
    return records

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
            # 加载condor环境
            text_to_write = """
CONDOR_HOST = pvm069.ihep.ac.cn

use feature:krb

SCHEDD_NAME = scheduler@pvm069.ihep.ac.cn

SEC_DEFAULT_AUTHENTICATION_METHODS = CLAIMTOBE
SEC_CLAIMTOBE_INCLUDE_DOMAIN = True

DAEMON_LIST = MASTER
CREDD_HOST = pvm069.ihep.ac.cn:9620

FILESYSTEM_DOMAIN = ihep.ac.cn
UID_DOMAIN = ihep.ac.cn
            """

            path_to_write = '/etc/condor/config.d/99-ihep-lookup.conf'

            with open(path_to_write, 'w') as f:
                f.write(text_to_write)



            # 查询
            job_id = sys.argv[1]
            schedd_name = sys.argv[2] # clusterTag即为schedd_name
            ClusterId, ProcId = job_id.split(".")
            condor_q_ret = condor_q_as_dicts('cm01.ihep.ac.cn', schedd_name,
                            constraint=f"ClusterId=={ClusterId} && ProcId=={ProcId}",
                            attributes=['RemoteHost'])
            if condor_q_ret == []:
                raise RuntimeError(f"No job found for {job_id}")
            RemoteHost = condor_q_ret[0]['RemoteHost']
            slot, node = RemoteHost.split("@")
            nodes = [node]
            # 按照json格式输出
            safe_output(job_id, nodes, slot, '')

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