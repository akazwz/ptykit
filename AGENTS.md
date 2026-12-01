# ptykit

Go 写的 PTY 基础库，供上层会话库和 Host 使用。

## 边界

- 只管：开终端、启动程序、读写、改尺寸、等退出、杀进程树。
- 不管：控制码解析、快照、会话、网络、账号、选择 Shell、环境变量白名单。
- 保持纯 Go，不引入 cgo，任何平台都能 `CGO_ENABLED=0` 交叉编译。

## 平台

- 系统差异放在 `_darwin.go`、`_linux.go`、`_windows.go`，公共接口只有一份。
- Windows 支持 Win10 22H2 和 Win11。固定自带一个微软官方 ConPTY 正式版，不写系统版兜底，也不为 Win10 写单独分支；若将来必须写，就放弃 Win10。
- ConPTY 文件用 `go:embed` 按架构嵌入 `_windows_<arch>.go`，其他平台的产物里不能有。运行时释放到用户缓存目录，每次加载前校验哈希。
- 进程树：macOS、Linux 用进程组，Windows 用 Job Object。

## 验证

- 交叉编译通过不等于可用。Windows 的结论必须来自真机或 CI 上的实际运行。
