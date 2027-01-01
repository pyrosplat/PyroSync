module pyrosync

go 1.24

replace golang.org/x/crypto => github.com/golang/crypto v0.31.0

replace golang.org/x/net => github.com/golang/net v0.21.0

replace golang.org/x/sys => github.com/golang/sys v0.28.0

replace golang.org/x/term => github.com/golang/term v0.27.0

replace golang.org/x/text => github.com/golang/text v0.21.0

replace golang.org/x/tools => github.com/golang/tools v0.6.0

replace golang.org/x/mod => github.com/golang/mod v0.8.0

replace golang.org/x/sync => github.com/golang/sync v0.10.0

require github.com/hirochachacha/go-smb2 v1.1.0

require (
	github.com/geoffgarside/ber v1.1.0 // indirect
	golang.org/x/crypto v0.19.0 // indirect
)

// vendor/github.com/hirochachacha/go-smb2/client.go is changed. Open, rename and remove let other devices
// read, rename and remove the file at the same time. And stat and queryDirectory ask for 64 KB
// instead of the largest size, which used up all credits and broke requests that overlap. Running "go mod vendor" undoes that.
