package ptykit

import _ "embed"

//go:embed conpty/amd64/conpty.dll
var conptyDLLData []byte

//go:embed conpty/amd64/OpenConsole.exe
var openConsoleX64Data []byte

// An amd64 process on an arm64 machine needs the arm64 console host.
//
//go:embed conpty/arm64/OpenConsole.exe
var openConsoleARM64Data []byte

var conptyDLL = conptyFile{"conpty.dll", conptyDLLData,
	"e971856f89748dc3b458125e9afdd79b5e9574a7c937676116d3cbbd3b71f492"}

var consoleHosts = map[uint16]conptyFile{
	imageFileMachineAMD64: {"OpenConsole.exe", openConsoleX64Data,
		"b17e48b07ef153b420f0a6e178bacd31fb4c3390e21ae746586213fc0719a775"},
	imageFileMachineARM64: {"OpenConsole.exe", openConsoleARM64Data,
		"c04334f450b5731930b63a28ac4da8a058367242dbcf2fb9b323ea25e5a23252"},
}
