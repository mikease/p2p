# Windows 签名与自动更新发布

正式更新链包含两层独立校验：发布清单使用离线 Ed25519 密钥签名；安装包使用受信任的 Windows Authenticode 代码签名证书签名并加时间戳。客户端只有在清单签名、文件大小、SHA-256 和 Authenticode 四项全部通过后才允许运行安装包。

## 密钥边界

- Ed25519 私钥必须位于仓库之外，不得提交或上传到 GitHub Release。
- 应用只内置公钥；当前公钥副本位于 `cmd/desktop/update.go`。
- Authenticode 使用公开 CA 签发、包含 Code Signing EKU 且带私钥的证书。开发者自签名证书不能作为公开更新使用。
- PFX 密码只通过进程环境变量 `VIRTUAL_LAN_SIGNING_PFX_PASSWORD` 传入，不写入脚本、日志或仓库。

## 生成离线更新密钥

仅在建立发布体系时执行一次：

```powershell
go run .\cmd\update-manifest -generate-key D:\secure\virtual-lan-update-ed25519.key
```

将 `.pub` 内容写入应用并经过代码审查；私钥应离线备份并限制读取权限。

## 构建正式安装包

证书已安装到当前用户或本机证书库时：

```powershell
.\scripts\build-windows-installer.ps1 `
  -RequireSignature `
  -CertificateThumbprint '<SHA1 thumbprint>' `
  -UpdatePrivateKeyPath 'D:\secure\virtual-lan-update-ed25519.key'
```

使用 PFX 时：

```powershell
$env:VIRTUAL_LAN_SIGNING_PFX_PASSWORD = '<temporary secret>'
.\scripts\build-windows-installer.ps1 `
  -RequireSignature `
  -PfxPath 'D:\secure\publisher.pfx' `
  -UpdatePrivateKeyPath 'D:\secure\virtual-lan-update-ed25519.key'
Remove-Item Env:\VIRTUAL_LAN_SIGNING_PFX_PASSWORD
```

脚本会签名并复验 `virtual-lan.exe`、`client.exe`、`desktop-service.exe` 和最终安装包，然后才生成 `update-manifest.json` 与 `update-manifest.json.sig`。任一签名或时间戳验证失败都会中止构建。把安装包、清单和清单签名作为同一个 GitHub Release 的资产上传。

不提供 `-RequireSignature` 时只能生成本机测试用的未签名包，并且脚本拒绝为其生成自动更新清单。
