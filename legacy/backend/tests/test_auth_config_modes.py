"""新增认证模式（oidc / passwd）的配置读取与启动校验测试。"""
from __future__ import annotations

import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "../.."))

import pytest

from backend import config as cfg


def test_valid_modes_include_oidc_passwd(monkeypatch):
    for mode in ("oidc", "passwd"):
        monkeypatch.setenv("JOBLENS_AUTH_MODE", mode)
        assert cfg.get_auth_mode() == mode


def test_invalid_mode_rejected(monkeypatch):
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "bogus")
    with pytest.raises(RuntimeError, match="JOBLENS_AUTH_MODE"):
        cfg.get_auth_mode()


def test_oidc_settings_defaults(monkeypatch):
    monkeypatch.setenv("JOBLENS_AUTH_OIDC_ISSUER", "https://ink-dev.ihep.ac.cn:9443/")
    monkeypatch.setenv("JOBLENS_AUTH_OIDC_CLIENT_ID", "joblens")
    monkeypatch.setenv(
        "JOBLENS_AUTH_OIDC_REDIRECT_URI",
        "https://ink.example.com/joblens/auth/oidc/callback",
    )
    monkeypatch.setenv("JOBLENS_AUTH_OIDC_ADMIN_GROUPS", '["ink-admin", "joblens-admin"]')
    monkeypatch.setenv("JOBLENS_AUTH_OIDC_SCOPES", "openid profile groups")
    settings = cfg.get_auth_oidc_settings()
    # issuer 尾斜杠应被剥除
    assert settings["issuer"] == "https://ink-dev.ihep.ac.cn:9443"
    assert settings["client_id"] == "joblens"
    assert settings["redirect_uri"] == "https://ink.example.com/joblens/auth/oidc/callback"
    assert settings["admin_groups"] == ["ink-admin", "joblens-admin"]
    assert settings["scopes"] == "openid profile groups"
    assert settings["timeout"] == 10
    assert settings["tls_verify"] is True


def test_oidc_settings_rejects_bad_admin_groups(monkeypatch):
    monkeypatch.setenv("JOBLENS_AUTH_OIDC_ADMIN_GROUPS", "not-json")
    with pytest.raises(RuntimeError, match="ADMIN_GROUPS"):
        cfg.get_auth_oidc_settings()


def test_admin_password_setting(monkeypatch):
    monkeypatch.setenv("JOBLENS_ADMIN_PASSWORD", "init-pass-123")
    assert cfg.get_admin_password() == "init-pass-123"
    monkeypatch.delenv("JOBLENS_ADMIN_PASSWORD", raising=False)
    assert cfg.get_admin_password() == ""


def test_validate_rejects_oidc_missing_issuer(monkeypatch):
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "oidc")
    monkeypatch.setenv("JOBLENS_AUTH_COOKIE_SECURE", "true")
    monkeypatch.delenv("JOBLENS_AUTH_OIDC_ISSUER", raising=False)
    monkeypatch.delenv("JOBLENS_AUTH_OIDC_CLIENT_ID", raising=False)
    monkeypatch.delenv("JOBLENS_AUTH_OIDC_REDIRECT_URI", raising=False)
    with pytest.raises(RuntimeError, match="oidc"):
        cfg.validate_auth_config()


def test_validate_rejects_oidc_insecure_cookie(monkeypatch):
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "oidc")
    monkeypatch.setenv("JOBLENS_AUTH_COOKIE_SECURE", "false")
    monkeypatch.setenv("JOBLENS_AUTH_OIDC_ISSUER", "https://sso.example")
    monkeypatch.setenv("JOBLENS_AUTH_OIDC_CLIENT_ID", "joblens")
    monkeypatch.setenv("JOBLENS_AUTH_OIDC_REDIRECT_URI", "https://ink.example.com/cb")
    with pytest.raises(RuntimeError, match="COOKIE_SECURE"):
        cfg.validate_auth_config()


def test_validate_passwd_allows_unset_admin_password(monkeypatch):
    # 未配置初始管理员密码只应告警（首次启动生成随机密码），不应拒绝启动
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "passwd")
    monkeypatch.setenv("JOBLENS_AUTH_COOKIE_SECURE", "true")
    monkeypatch.delenv("JOBLENS_ADMIN_PASSWORD", raising=False)
    cfg.validate_auth_config()


def test_validate_passwd_rejects_insecure_cookie(monkeypatch):
    monkeypatch.setenv("JOBLENS_AUTH_MODE", "passwd")
    monkeypatch.setenv("JOBLENS_AUTH_COOKIE_SECURE", "false")
    with pytest.raises(RuntimeError, match="COOKIE_SECURE"):
        cfg.validate_auth_config()
