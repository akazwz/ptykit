# Bundled ConPTY

Unmodified files from the NuGet package
[Microsoft.Windows.Console.ConPTY](https://www.nuget.org/packages/Microsoft.Windows.Console.ConPTY)
1.25.261109001, published by Microsoft under the MIT license.

Package SHA-256: `3d77f535df848e44225c2a8912ac844fecb23f3057732b639f3034b587496f09`

| File here | File in the package | SHA-256 |
| --- | --- | --- |
| `amd64/conpty.dll` | `runtimes/win-x64/native/conpty.dll` | `e971856f89748dc3b458125e9afdd79b5e9574a7c937676116d3cbbd3b71f492` |
| `amd64/OpenConsole.exe` | `build/native/runtimes/x64/OpenConsole.exe` | `b17e48b07ef153b420f0a6e178bacd31fb4c3390e21ae746586213fc0719a775` |
| `arm64/conpty.dll` | `runtimes/win-arm64/native/conpty.dll` | `3608cef830a1c4fbbf3981594ad3f64ebe2df6db98fe43a48a4ca7d2875d8959` |
| `arm64/OpenConsole.exe` | `build/native/runtimes/arm64/OpenConsole.exe` | `c04334f450b5731930b63a28ac4da8a058367242dbcf2fb9b323ea25e5a23252` |

`LICENSE` and `NOTICE.md` are from the
[microsoft/terminal](https://github.com/microsoft/terminal) tag v1.25.3131.0.

`OpenConsole.exe` must match the machine, not the process, so amd64 builds
embed both. To upgrade, replace the files, then update this table and the
version and hashes in `../conpty_files*.go`.
