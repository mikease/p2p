# Wintun runtime

Download the official Wintun 0.14.1 archive from <https://www.wintun.net/> and
copy the Windows amd64 DLL used by the current release build to:

```text
third_party/wintun/wintun.dll
```

`scripts/validate-wintun.ps1` validates both the PE machine type (`0x8664`) and
the Authenticode signature, and `scripts/build-windows.ps1` runs it before and
after copying the DLL into a Windows amd64 release.
This prevents an x86 or unsigned DLL from producing a package that only fails
after the user attempts to create the virtual adapter.

The official SHA-256 for the complete 0.14.1 ZIP is:

```text
07c256185d6ee3652e09fa55c0b673e2624b565e02c4b9091c79ca7d2f24ef51
```

Only the official precompiled and signed DLL should be distributed. The DLL is
not copied into this repository automatically so its included license remains
visible and can be reviewed as part of packaging.
