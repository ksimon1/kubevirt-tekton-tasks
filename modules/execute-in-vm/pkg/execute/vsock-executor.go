package execute

import (
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	cmd2 "github.com/kubevirt/kubevirt-tekton-tasks/modules/execute-in-vm/pkg/cmd"
	"github.com/kubevirt/kubevirt-tekton-tasks/modules/execute-in-vm/pkg/execattributes"
	"github.com/kubevirt/kubevirt-tekton-tasks/modules/execute-in-vm/pkg/utils/log"
	"github.com/kubevirt/kubevirt-tekton-tasks/modules/execute-in-vm/pkg/utils/parse"
	"github.com/kubevirt/kubevirt-tekton-tasks/modules/shared/pkg/options"
	"go.uber.org/zap"
	kubevirtv1 "kubevirt.io/api/core/v1"
	"kubevirt.io/client-go/kubecli"
	kvcorev1 "kubevirt.io/client-go/kubevirt/typed/core/v1"
)

const vsockLocalHost = "127.0.0.1"

type vsockStreamFactory func() (kvcorev1.StreamInterface, error)

type vsockExecutor struct {
	clioptions *parse.CLIOptions
	ssh        execattributes.SSHAttributes
	openStream vsockStreamFactory
}

func newVsockExecutor(clioptions *parse.CLIOptions, execAttributes execattributes.ExecAttributes, vmiInterface kubecli.VirtualMachineInstanceInterface) *vsockExecutor {
	vmiName := clioptions.VirtualMachineName
	sshAttributes := execAttributes.GetSSHAttributes()

	return &vsockExecutor{
		clioptions: clioptions,
		ssh:        sshAttributes,
		openStream: func() (kvcorev1.StreamInterface, error) {
			vsockOptions, err := newVSOCKOptions(sshAttributes.GetPort())
			if err != nil {
				return nil, err
			}
			return vmiInterface.VSOCK(vmiName, vsockOptions)
		},
	}
}

func (e *vsockExecutor) Init(ipAddress string) error {
	return prepareSSHFiles(e.ssh, vsockLocalHost)
}

func (e *vsockExecutor) TestConnection() bool {
	stream, err := e.openStream()
	if err != nil {
		log.Logger().Debug("could not open VSOCK stream", zap.Error(err))
		return false
	}

	conn := stream.AsConn()
	if conn == nil {
		return false
	}
	conn.Close()
	return true
}

func (e *vsockExecutor) RemoteExecute(timeout time.Duration) error {
	listener, err := net.Listen("tcp", net.JoinHostPort(vsockLocalHost, "0"))
	if err != nil {
		return fmt.Errorf("cannot create local VSOCK bridge listener: %v", err)
	}
	defer listener.Close()

	stream, err := e.openStream()
	if err != nil {
		return err
	}
	vsockConn := stream.AsConn()
	if vsockConn == nil {
		return fmt.Errorf("VSOCK stream did not provide a connection")
	}
	defer vsockConn.Close()

	localPort := listener.Addr().(*net.TCPAddr).Port
	args := vsockSSHArgs(e.ssh.GetUser(), e.ssh.GetAdditionalSSHOptions(), e.clioptions.GetScript(), localPort)
	log.Logger().Debug("executing ssh command over VSOCK with options: " + strings.Join(args[:len(args)-1], " "))

	cmd := exec.Command(e.ssh.GetSSHExecutableName(), args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	cmdErr := make(chan error, 1)
	go func() {
		cmdErr <- cmd2.RunCmdWithTimeout(timeout, cmd)
	}()

	type acceptedConnection struct {
		conn net.Conn
		err  error
	}
	accepted := make(chan acceptedConnection, 1)

	go func() {
		conn, err := listener.Accept()
		accepted <- acceptedConnection{conn: conn, err: err}
	}()

	var localConn net.Conn
	select {
	case result := <-accepted:
		if result.err != nil {
			vsockConn.Close()
			if cmdRunErr := <-cmdErr; cmdRunErr != nil {
				return cmdRunErr
			}
			return fmt.Errorf("cannot accept local SSH connection: %v", result.err)
		}
		localConn = result.conn
	case err := <-cmdErr:
		return err
	}
	defer localConn.Close()

	copyErr := make(chan error, 2)
	go func() {
		_, err := io.Copy(vsockConn, localConn)
		copyErr <- err
	}()
	go func() {
		_, err := io.Copy(localConn, vsockConn)
		copyErr <- err
	}()

	err = <-cmdErr
	localConn.Close()
	vsockConn.Close()
	<-copyErr
	<-copyErr
	return err
}

func newVSOCKOptions(port int) (*kubevirtv1.VSOCKOptions, error) {
	if port <= 0 || port > math.MaxUint32 {
		return nil, fmt.Errorf("invalid VSOCK port %d, must be between 1 and %d", port, math.MaxUint32)
	}

	useTLS := false
	return &kubevirtv1.VSOCKOptions{
		TargetPort: uint32(port), //nolint:gosec // bounds-checked above
		UseTLS:     &useTLS,
	}, nil
}

func vsockSSHArgs(user string, additionalSSHOptions []string, script string, localPort int) []string {
	opts := options.NewCommandOptionsFromArray(withoutSSHPortOption(additionalSSHOptions))
	opts.AddOption("-o", "HostKeyAlias="+vsockLocalHost)
	opts.AddOption("-p", strconv.Itoa(localPort))
	opts.AddValue(user + "@" + vsockLocalHost)
	opts.AddValue("--")
	opts.AddValue(script)

	return opts.GetAll()
}

func withoutSSHPortOption(sshOptions []string) []string {
	withoutPort := make([]string, 0, len(sshOptions))

	for i := 0; i < len(sshOptions); i++ {
		option := sshOptions[i]
		if option == "-p" || option == "--port" {
			if i+1 < len(sshOptions) && !strings.HasPrefix(sshOptions[i+1], "-") {
				i++
			}
			continue
		}
		if strings.HasPrefix(option, "-p") && len(option) > 2 {
			continue
		}
		if strings.HasPrefix(option, "--port=") {
			continue
		}

		withoutPort = append(withoutPort, option)
	}

	return withoutPort
}
