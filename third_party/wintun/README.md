# Wintun 运行库

从 [Wintun 官方网站](https://www.wintun.net/)下载 Wintun 0.14.1 压缩包，并把当前 Windows amd64 发布版本使用的 DLL 复制到：

```text
third_party/wintun/wintun.dll
```

`scripts/validate-wintun.ps1` 会同时验证：

- PE 机器类型必须为 amd64（`0x8664`）。
- Authenticode 数字签名必须有效。

`scripts/build-windows.ps1` 会在复制 DLL 前后分别执行该校验，防止把 x86 或未签名 DLL 打入 amd64 发布包，避免用户创建虚拟网卡时才发现运行失败。

Wintun 0.14.1 官方完整 ZIP 的 SHA-256：

```text
07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51
```

只能分发官方预编译并签名的 DLL。项目不会自动把 DLL 从网络复制进仓库，以便在打包时保留并检查随附许可证。
