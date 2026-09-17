"""
JobLens 状态码枚举（独立版，无 FastINK 依赖）。
"""
from enum import Enum


class PluginStatus(str, Enum):
    """
    JobLens 插件状态码。

    C 系列：通用状态码
    A 系列：认证状态码
    R 系列：资源状态码
    F 系列：文件系统状态码
    M 系列：监控状态码
    U 系列：用户仪表盘状态码
    S 系列：服务状态码
    J 系列：JobLens 专用状态码
    """
    # 通用
    SUCCESS = "200"
    OK = "200"
    INTERNAL_ERROR = "500"

    # 文件系统
    DIR_CREATE_ERROR = "F02"
    PATH_INVALID = "F03"
    EMPTY_PATH = "F04"
    PATH_NOT_EXIST = "F05"
    PERMMISSION_DENIED = "F06"
    TYPE_INVALID = "F07"
    FS_UNKNOWN_ERROR = "F08"
    NOT_OVERWRITE = "F10"
    PARAM_ERROR = "F09"
    PATH_EXIST = "F11"

    # JobLens
    JOB_NOT_EXIST = "J01"
    JOB_ADD_ERROR = "J02"
    JOB_TYPE_INVALID = "J03"
    WORKNODE_JOBLENS_ERROR = "J04"
    STOP_BUT_RECORDED = "J05"
    NO_RECORD_FOR_JOB = "J06"