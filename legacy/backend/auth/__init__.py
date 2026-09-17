"""JobLens 认证领域包。

- state.py   session / OIDC login-state 的 SQLite 存储
- routes.py  外部票据交换路由 + 共享 cookie 工具
- oidc.py    OIDC authorization-code + PKCE 客户端
- passwd.py  本地口令凭证 + 访问码管理
"""
