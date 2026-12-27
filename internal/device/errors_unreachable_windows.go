package device

import "golang.org/x/sys/windows"

// Go's syscall.ECONNREFUSED and its like are made-up numbers on Windows, which no socket
// call answers: Winsock's own codes are what a failed read, write or connect carries.
var unreachableErrors = []error{
	windows.WSAECONNREFUSED, windows.WSAETIMEDOUT, windows.WSAEHOSTUNREACH,
	windows.WSAENETUNREACH, windows.WSAENETDOWN, windows.WSAEHOSTDOWN, windows.WSAEADDRNOTAVAIL,
}
