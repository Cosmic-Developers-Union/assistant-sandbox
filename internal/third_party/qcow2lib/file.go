package qcow2

/*
Copyright (c) 2023 Yunpeng Deng
Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:
The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.
THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
*/

import (
	"context"
	"io"
	"unsafe"
)

func pwritev(_ context.Context, file Storage, iov []iovec, count int, offset uint64) (uint64, error) {
	var written uint64
	for _, item := range iov[:count] {
		buffer := unsafe.Slice((*byte)(item.iov_base), item.iov_len)
		n, err := file.WriteAt(buffer, int64(offset+written))
		written += uint64(n)
		if err != nil {
			return written, err
		}
		if n != len(buffer) {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

func preadv(_ context.Context, file Storage, iov []iovec, count int, offset uint64) (uint64, error) {
	var read uint64
	for _, item := range iov[:count] {
		buffer := unsafe.Slice((*byte)(item.iov_base), item.iov_len)
		n, err := file.ReadAt(buffer, int64(offset+read))
		read += uint64(n)
		if err != nil {
			return read, err
		}
		if n != len(buffer) {
			return read, io.ErrUnexpectedEOF
		}
	}
	return read, nil
}
