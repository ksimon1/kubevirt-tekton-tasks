package execute

import (
	"errors"
	"math"
	"net"

	kvcorev1 "kubevirt.io/client-go/kubevirt/typed/core/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type fakeVsockStream struct {
	conn net.Conn
}

func (f *fakeVsockStream) Stream(_ kvcorev1.StreamOptions) error {
	return nil
}

func (f *fakeVsockStream) AsConn() net.Conn {
	return f.conn
}

var _ = Describe("VSOCK executor", func() {
	DescribeTable("creates VSOCK options", func(port int, shouldSucceed bool) {
		options, err := newVSOCKOptions(port)

		if shouldSucceed {
			Expect(err).Should(Succeed())
			Expect(options.TargetPort).To(Equal(uint32(port)))
			Expect(options.UseTLS).NotTo(BeNil())
			Expect(*options.UseTLS).To(BeFalse())
		} else {
			Expect(err).Should(HaveOccurred())
			Expect(options).To(BeNil())
		}
	},
		Entry("default SSH port", 22, true),
		Entry("custom SSH port", 8022, true),
		Entry("large VSOCK port", math.MaxUint32, true),
		Entry("zero port", 0, false),
		Entry("negative port", -1, false),
		Entry("port larger than uint32", math.MaxUint32+1, false),
	)

	DescribeTable("removes the SSH target port option", func(options []string, expected []string) {
		Expect(withoutSSHPortOption(options)).To(Equal(expected))
	},
		Entry("no port option", []string{"-C", "-o", "X=y"}, []string{"-C", "-o", "X=y"}),
		Entry("separated short port", []string{"-C", "-p", "8022", "-o", "X=y"}, []string{"-C", "-o", "X=y"}),
		Entry("combined short port", []string{"-C", "-p8022"}, []string{"-C"}),
		Entry("separated long port", []string{"--port", "8022", "-C"}, []string{"-C"}),
		Entry("assigned long port", []string{"--port=8022", "-C"}, []string{"-C"}),
	)

	It("builds SSH arguments for the local VSOCK bridge", func() {
		args := vsockSSHArgs("fedora", []string{"-C", "-p", "8022"}, "echo hello", 12345)

		Expect(args).To(Equal([]string{"-C", "-o", "HostKeyAlias=127.0.0.1", "-p", "12345", "fedora@127.0.0.1", "--", "echo hello"}))
	})

	It("tests a successful VSOCK connection", func() {
		client, server := net.Pipe()
		defer client.Close()

		executor := &vsockExecutor{
			openStream: func() (kvcorev1.StreamInterface, error) {
				return &fakeVsockStream{conn: server}, nil
			},
		}

		Expect(executor.TestConnection()).To(BeTrue())
		Expect(client.Close()).To(Succeed())
	})

	It("fails the VSOCK connection test when the stream cannot be opened", func() {
		executor := &vsockExecutor{
			openStream: func() (kvcorev1.StreamInterface, error) {
				return nil, errors.New("cannot connect")
			},
		}

		Expect(executor.TestConnection()).To(BeFalse())
	})
})
