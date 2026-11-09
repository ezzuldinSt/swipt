package computer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/swipt-automation/swipt/internal/api"
	"github.com/swipt-automation/swipt/internal/automation"
	"github.com/swipt-automation/swipt/internal/console"
	"github.com/swipt-automation/swipt/internal/coredevice"
	"github.com/swipt-automation/swipt/internal/device"
	"github.com/swipt-automation/swipt/internal/devtools"
	"github.com/swipt-automation/swipt/internal/graphics"
	"github.com/swipt-automation/swipt/internal/log"
)

const (
	lockFile       = "server.lock"
	swipletsFolder = "Swiplets"
	symbolsFolder  = "Symbols"
	shutdownGrace  = 2 * time.Second
)

type Options struct {
	Device       string
	Passcode     string
	PasscodeType string
	DiskImage    string
	// Relay keeps a device on Wi-Fi behind usbmuxd's relay, as RelayVariable
	// does, instead of connecting to its network address.
	Relay   bool
	Version string
	Logs    *log.Factory
	Output  io.Writer
}

func Run(ctx context.Context, options Options) error {
	passcodeKind, err := passcodeType(options.PasscodeType)
	if err != nil {
		return err
	}
	runInForeground(options.Logs.NewLogger("server"))
	directory, caches, err := directories()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	stored, err := loadSettings(directory)
	if err != nil {
		return err
	}
	host := serverHost()
	url := func() string {
		return "http://" + net.JoinHostPort(host, strconv.Itoa(stored.Port))
	}
	held, err := acquire(filepath.Join(directory, lockFile), url())
	if err != nil {
		return err
	}
	defer held.Close()
	known := newKnownDevices(directory)
	relay := relayForced(options.Relay, os.Getenv(RelayVariable))
	deviceLogger := options.Logs.NewLogger("device")
	if err = awaitUsbmuxd(ctx, deviceLogger); err != nil {
		return err
	}
	paired, err := chooseReachable(ctx, options.Device, known, relay, deviceLogger)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", listenAddress(stored.Port))
	if addressUnavailable(err) {
		stored.Port = randomPort()
		if err = stored.save(directory); err != nil {
			return err
		}
		listener, err = net.Listen("tcp", listenAddress(stored.Port))
	}
	if err != nil {
		return E.Cause(err, "listen on port ", stored.Port)
	}
	defer listener.Close()

	diskImage := options.DiskImage
	if diskImage == "" {
		if _, err := os.Stat(diskImages(directory)); err == nil {
			diskImage = diskImages(directory)
		}
	}
	route := newRouter(paired.UDID, paired.Name, relay, known, deviceLogger)
	connection := device.New(device.Options{
		Name:    paired.Name,
		Connect: route.connect,
		Moved: func(ctx context.Context, connected *coredevice.Device) bool {
			_, remote := connected.TransportAddr()
			return route.moved(ctx, remote)
		},
		Logger:             deviceLogger,
		Observer:           observer{},
		DiskImageDirectory: diskImage,
	})
	if options.Passcode != "" {
		if err = connection.UpdateSettings(device.Settings{AutoUnlockPasscode: options.Passcode, AutoUnlockPasscodeType: passcodeKind}); err != nil {
			return err
		}
	}
	if err = connection.Start(); err != nil {
		return err
	}
	defer connection.Close()
	screens := graphics.New(graphics.Options{Connection: connection, Logger: options.Logs.NewLogger("graphics")})
	swiplets := automation.New(automation.Options{
		Device:     connection.Phone(),
		Directory:  filepath.Join(directory, swipletsFolder),
		Caches:     filepath.Join(caches, swipletsFolder),
		Languages:  Languages(),
		LogFactory: options.Logs,
		Graphics:   screens,
	})
	swiplets.Start()
	defer swiplets.Close()

	stop := make(chan struct{})
	var stopOnce sync.Once
	// The token of the viewer and the console changes at every start; it keeps pages of other
	// sites, which can reach 127.0.0.1 too, from watching or touching the device.
	var secret [16]byte
	if _, err = rand.Read(secret[:]); err != nil {
		return E.Cause(err, "make the viewer's token")
	}
	viewerToken := hex.EncodeToString(secret[:])
	liveView := newViewer(screens, connection.Phone(), viewerToken, options.Logs.NewLogger("viewer"))
	developer := devtools.New(ctx, connection.Phone(), filepath.Join(directory, symbolsFolder), options.Logs.NewLogger("developer"))
	defer developer.Close()
	server := api.New(api.Options{
		Device: connection, Swiplets: swiplets, Logs: options.Logs, Logger: options.Logs.NewLogger("api"),
		AppVersion: options.Version, AppBuild: appBuild,
		Shutdown: func() { stopOnce.Do(func() { close(stop) }) },
		Viewer:   liveView, Developer: developer,
		Console: console.New(console.Options{Developer: developer, Token: viewerToken}),
	})
	advertisement, err := advertise(ctx, stored.Port)
	if err != nil {
		return err
	}
	defer advertisement.Close()
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener, "", nil) }()
	fmt.Fprintln(options.Output, "Device:", paired.Name, "("+paired.UDID+")")
	fmt.Fprintln(options.Output, "Swipt API:", url())
	fmt.Fprintln(options.Output, "MCP:", url()+api.MCPPath)
	if liveView != nil {
		fmt.Fprintln(options.Output, "Viewer:", url()+"/viewer?token="+viewerToken)
	}
	fmt.Fprintln(options.Output, "Console:", url()+console.Path+"?token="+viewerToken)
	select {
	case <-ctx.Done():
	case <-stop:
	case err = <-served:
		if err != nil {
			return E.Cause(err, "serve the API")
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if err = server.Shutdown(shutdownCtx); err != nil {
		options.Logs.NewLogger("api").Debug("stopped: ", err)
	}
	return nil
}

func passcodeType(name string) (device.PasscodeType, error) {
	switch name {
	case "", "pin":
		return device.PasscodePIN, nil
	case "numeric":
		return device.PasscodeNumeric, nil
	case "alphanumeric":
		return device.PasscodeAlphanumeric, nil
	default:
		return 0, E.New("unknown passcode type ", name, "; it is pin, numeric or alphanumeric")
	}
}
