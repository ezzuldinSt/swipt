// The lockdownd session follows go-ios (ios/lockdown.go,
// ios/startsession.go; MIT, Copyright (c) 2019 danielpaulus).

package lockdown

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"sync"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	"github.com/swipt-automation/swipt/internal/coredevice/rsd"

	"howett.net/plist"
)

const Port = 62078

const (
	// go-ios opens CoreDeviceProxy through lockdownd, then exchanges CDTunnel
	// parameters over that connection (go-ios ca2c56d,
	// ios/tunnel/tunnel_lockdown.go:15-28; ios/tunnel/tunnel.go:266-305).
	CoreDeviceProxy = "com.apple.internal.devicecompute.CoreDeviceProxy"

	// pymobiledevice3 reaches remotepairingdeviced's RPPairing control channel
	// through this lockdownd service, where pair-setup needs no consent on the
	// device (pymobiledevice3 9c33842,
	// pymobiledevice3/remote/tunnel_service.py:1398-1431).
	RemotePairing = "com.apple.dt.remotepairingdeviced.lockdown"
)

const progName = "swipt"

var ErrNotPairRecord = E.New("lockdown: not a pair record")

type PairRecord struct {
	HostID      string
	SystemBUID  string
	UDID        string
	Certificate tls.Certificate
	// WiFiMACAddress is the device's Wi-Fi address, such as
	// "a2:b4:c6:d8:e0:f2", which names its _apple-mobdev2._tcp instance.
	WiFiMACAddress string
	// DeviceKey is the public key of the certificate the host made for the device when they
	// paired (its SubjectPublicKeyInfo), which the device proves it holds in a session's TLS;
	// nil when the record has none.
	DeviceKey []byte
}

// jitterbugpair writes the usbmuxd pair record with the device's UDID added
// (Jitterbug b0449f1, JitterbugPair/main.c:162-184; libimobiledevice c6f89de,
// common/userpref.c:322-341).
type pairRecordFile struct {
	HostID            string `plist:"HostID"`
	SystemBUID        string `plist:"SystemBUID"`
	UDID              string `plist:"UDID"`
	HostCertificate   []byte `plist:"HostCertificate"`
	HostPrivateKey    []byte `plist:"HostPrivateKey"`
	WiFiMACAddress    string `plist:"WiFiMACAddress"`
	DeviceCertificate []byte `plist:"DeviceCertificate"`
}

func ParsePairRecord(data []byte) (*PairRecord, error) {
	var file pairRecordFile
	_, err := plist.Unmarshal(data, &file)
	if err != nil || file.HostID == "" || len(file.HostCertificate) == 0 {
		return nil, ErrNotPairRecord
	}
	certificate, err := tls.X509KeyPair(file.HostCertificate, file.HostPrivateKey)
	if err != nil {
		return nil, E.Cause(err, "load pair record certificate")
	}
	record := &PairRecord{
		HostID:         file.HostID,
		SystemBUID:     file.SystemBUID,
		UDID:           file.UDID,
		Certificate:    certificate,
		WiFiMACAddress: file.WiFiMACAddress,
	}
	if block, _ := pem.Decode(file.DeviceCertificate); block != nil {
		if device, err := x509.ParseCertificate(block.Bytes); err == nil {
			record.DeviceKey = device.RawSubjectPublicKeyInfo
		}
	}
	return record, nil
}

// VerifyDevice names the environment variable that makes a session refuse a device that does
// not prove it is the paired one. Without it the check only warns.
//
// A session's TLS took any certificate before, and over Wi-Fi the device is whoever answers at
// its address: anyone on the network could stand in for it, take what is sent to it and answer
// in its name. The pair record holds the certificate the host made for the device at pairing,
// and the device's side of the TLS is checked against its key. That the device presents this
// certificate is how lockdown's pairing is documented (libimobiledevice's userpref and
// lockdown; its own sessions verify nothing), and has not been confirmed against this port's
// device yet, so the check does not refuse by itself: set SWIPT_VERIFY_DEVICE=1 once the log
// shows no warning.
const VerifyDevice = "SWIPT_VERIFY_DEVICE"

var warnDevice sync.Once

// tlsConfig is the session's TLS as the host of the pair record.
func (r *PairRecord) tlsConfig(logger logger.ContextLogger) *tls.Config {
	enforce := os.Getenv(VerifyDevice) == "1"
	return &tls.Config{
		Certificates: []tls.Certificate{r.Certificate},
		// The device's certificate is of the host's own making, which no root vouches for:
		// it is checked against the pair record below.
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(certificates [][]byte, _ [][]*x509.Certificate) error {
			problem := r.deviceProblem(certificates)
			if problem == "" {
				return nil
			}
			if enforce {
				return E.New("lockdown: ", problem, "; the device is not taken for the paired one (", VerifyDevice, "=1)")
			}
			warnDevice.Do(func() {
				logger.Warn("lockdown: ", problem, "; set ", VerifyDevice, "=1 to refuse such a device")
			})
			return nil
		},
	}
}

// deviceProblem tells what keeps the certificates a peer presented from proving it the paired
// device, or nothing.
func (r *PairRecord) deviceProblem(certificates [][]byte) string {
	if len(r.DeviceKey) == 0 {
		return "the pair record holds no device certificate to check the device against"
	}
	if len(certificates) == 0 {
		return "the device presented no certificate"
	}
	presented, err := x509.ParseCertificate(certificates[0])
	if err != nil {
		return "the device's certificate does not parse: " + err.Error()
	}
	if !bytes.Equal(presented.RawSubjectPublicKeyInfo, r.DeviceKey) {
		return "the device's certificate is not the one of its pair record"
	}
	return ""
}

// A RefusedError is a service lockdown answered it does not start.
type RefusedError struct {
	Service string
	Message string
}

func (e *RefusedError) Error() string {
	return "lockdown StartService " + e.Service + ": " + e.Message
}

type Dialer func(ctx context.Context, port uint16) (net.Conn, error)

func GetValue(ctx context.Context, dial Dialer, key string) (any, error) {
	conn, err := dial(ctx, Port)
	if err != nil {
		return nil, E.Cause(err, "connect to lockdown")
	}
	defer conn.Close()
	reply, err := rsd.NewPlistConn(conn).Request(ctx, map[string]any{
		"Label":   progName,
		"Request": "GetValue",
		"Key":     key,
	})
	if err != nil {
		return nil, E.Cause(err, "lockdown GetValue ", key)
	}
	if message, failed := reply["Error"]; failed {
		return nil, E.New("lockdown GetValue ", key, ": ", fmt.Sprint(message))
	}
	return reply["Value"], nil
}

func DialService(ctx context.Context, record *PairRecord, dial Dialer, service string, logger logger.ContextLogger) (net.Conn, error) {
	tlsConfig := record.tlsConfig(logger)
	conn, err := dial(ctx, Port)
	if err != nil {
		return nil, E.Cause(err, "connect to lockdown")
	}
	defer conn.Close()
	lockdown := rsd.NewPlistConn(conn)
	reply, err := lockdown.Request(ctx, map[string]any{
		"Label":           progName,
		"ProtocolVersion": "2",
		"Request":         "StartSession",
		"HostID":          record.HostID,
		"SystemBUID":      record.SystemBUID,
	})
	if err != nil {
		return nil, E.Cause(err, "lockdown StartSession")
	}
	if message, failed := reply["Error"]; failed {
		return nil, E.New("lockdown StartSession: ", fmt.Sprint(message))
	}
	if reply["EnableSessionSSL"] != true && os.Getenv(VerifyDevice) == "1" {
		return nil, E.New("lockdown StartSession: the device started no encrypted session, so it cannot prove it is the paired one (", VerifyDevice, "=1)")
	}
	if reply["EnableSessionSSL"] == true {
		tlsConn := tls.Client(conn, tlsConfig)
		err = tlsConn.HandshakeContext(ctx)
		if err != nil {
			return nil, E.Cause(err, "lockdown TLS")
		}
		lockdown = rsd.NewPlistConn(tlsConn)
	}
	reply, err = lockdown.Request(ctx, map[string]any{
		"Label":           progName,
		"ProtocolVersion": "2",
		"Request":         "StartService",
		"Service":         service,
	})
	if err != nil {
		return nil, E.Cause(err, "lockdown StartService ", service)
	}
	if message, failed := reply["Error"]; failed {
		return nil, &RefusedError{Service: service, Message: fmt.Sprint(message)}
	}
	port, _ := reply["Port"].(uint64)
	if port == 0 || port > 65535 {
		return nil, E.New("lockdown StartService ", service, ": no port in ", fmt.Sprint(reply))
	}
	logger.Debug("started lockdown service ", service, " on port ", port)
	serviceConn, err := dial(ctx, uint16(port))
	if err != nil {
		return nil, E.Cause(err, "connect to ", service)
	}
	if reply["EnableServiceSSL"] == true {
		tlsConn := tls.Client(serviceConn, tlsConfig)
		err = tlsConn.HandshakeContext(ctx)
		if err != nil {
			serviceConn.Close()
			return nil, E.Cause(err, service, " TLS")
		}
		return tlsConn, nil
	}
	return serviceConn, nil
}
