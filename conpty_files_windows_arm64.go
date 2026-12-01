package ptykit

import _ "embed"

//go:embed conpty/arm64/conpty.dll
var conptyDLLData []byte

//go:embed conpty/arm64/OpenConsole.exe
var openConsoleARM64Data []byte

var conptyDLL = conptyFile{"conpty.dll", conptyDLLData,
	"3608cef830a1c4fbbf3981594ad3f64ebe2df6db98fe43a48a4ca7d2875d8959"}

var consoleHosts = map[uint16]conptyFile{
	imageFileMachineARM64: {"OpenConsole.exe", openConsoleARM64Data,
		"c04334f450b5731930b63a28ac4da8a058367242dbcf2fb9b323ea25e5a23252"},
}
