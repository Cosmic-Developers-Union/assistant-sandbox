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
	"fmt"
	"io"
)

func newRawDriver() *BlockDriver {
	return &BlockDriver{
		FormatName:           "raw",
		IsFormat:             true,
		SupportBacking:       false,
		bdrv_create:          raw_create,
		bdrv_open:            raw_open,
		bdrv_close:           raw_close,
		bdrv_flush_to_disk:   raw_flush_to_disk,
		bdrv_getlength:       raw_getlength,
		bdrv_preadv:          raw_preadv,
		bdrv_pwritev:         raw_pwritev,
		bdrv_block_status:    raw_block_status,
		bdrv_pwrite_zeroes:   raw_pwrite_zeroes,
		bdrv_copy_range_from: raw_copy_range_from,
		bdrv_copy_range_to:   raw_copy_range_to,
	}
}

// Storage is the physical backing for a QCOW2 image. The caller owns its lifetime.
type Storage interface {
	io.ReaderAt
	io.WriterAt
	Size() int64
	Sync() error
}

const OPT_STORAGE = "storage"

func raw_create(_ string, options map[string]any) error {
	if _, ok := options[OPT_STORAGE].(Storage); !ok {
		return Err_IncompleteParameters
	}
	return nil
}

func raw_open(filename string, options map[string]any, flags int) (*BlockDriverState, error) {
	storage, ok := options[OPT_STORAGE].(Storage)
	if !ok {
		return nil, Err_IncompleteParameters
	}
	return &BlockDriverState{
		filename:         filename,
		opaque:           &BDRVRawState{File: storage},
		RequestAlignment: DEFAULT_ALIGNMENT,
		MaxTransfer:      DEFAULT_MAX_TRANSFER,
		OpenFlags:        flags,
	}, nil
}

func raw_close(*BlockDriverState) {}

func raw_getlength(bs *BlockDriverState) (uint64, error) {
	return uint64(bs.opaque.(*BDRVRawState).File.Size()), nil
}

func raw_preadv(bs *BlockDriverState, offset uint64, bytes uint64,
	qiov *QEMUIOVector, flags BdrvRequestFlags) error {
	return raw_preadv_part(bs, offset, bytes, qiov, 0, flags)
}

func raw_preadv_part(bs *BlockDriverState, offset uint64, bytes uint64,
	qiov *QEMUIOVector, qiovOffset uint64, flags BdrvRequestFlags) error {

	var localQiov QEMUIOVector
	var err error
	s := bs.opaque.(*BDRVRawState)
	if s == nil || s.File == nil {
		return Err_NullObject
	}

	if qiovOffset > 0 || bytes != qiov.size {
		qemu_iovec_init_slice(&localQiov, qiov, qiovOffset, bytes)
		qiov = &localQiov
	}

	//call physical read for the qiov buffer
	ctx := context.Background()
	_, err = preadv(ctx, s.File, qiov.iov, qiov.niov, offset)
	if qiov == &localQiov {
		qemu_iovec_destroy(&localQiov)
	}
	return err
}

func raw_pwritev(bs *BlockDriverState, offset uint64, bytes uint64,
	qiov *QEMUIOVector, flags BdrvRequestFlags) error {
	return raw_pwritev_part(bs, offset, bytes, qiov, 0, flags)
}

func raw_pwritev_part(bs *BlockDriverState, offset uint64, bytes uint64,
	qiov *QEMUIOVector, qiovOffset uint64, flags BdrvRequestFlags) error {

	s := bs.opaque.(*BDRVRawState)
	var localQiov QEMUIOVector
	var err error
	if s == nil || s.File == nil {
		return Err_NullObject
	}

	if qiovOffset > 0 || bytes != qiov.size {
		qemu_iovec_init_slice(&localQiov, qiov, qiovOffset, bytes)
		qiov = &localQiov
	}

	//call physical read for the qiov buffer
	ctx := context.Background()
	_, err = pwritev(ctx, s.File, qiov.iov, qiov.niov, offset)
	if qiov == &localQiov {
		qemu_iovec_destroy(&localQiov)
	}
	return err
}

func raw_flush_to_disk(bs *BlockDriverState) error {
	s := bs.opaque.(*BDRVRawState)
	return s.File.Sync()
}

func raw_block_status(bs *BlockDriverState, wantZero bool, offset uint64,
	bytes uint64, pnum *uint64, tmap *uint64, file **BlockDriverState) (uint64, error) {
	fmt.Println("[raw_block_status] no implementation")
	return 0, nil
}

func raw_pwrite_zeroes(bs *BlockDriverState, offset uint64, bytes uint64, flags BdrvRequestFlags) error {
	fmt.Println("[raw_pwrite_zeroes] no implementation")
	return nil
}

func raw_copy_range_from(bs *BlockDriverState, src *BdrvChild, offset uint64,
	dst *BdrvChild, dstOffset uint64, bytes uint64,
	readFlags BdrvRequestFlags, writeFlags BdrvRequestFlags) error {
	fmt.Println("[raw_copy_range_from] no implementation")
	return nil
}

func raw_copy_range_to(bs *BlockDriverState, src *BdrvChild, offset uint64,
	dst *BdrvChild, dstOffset uint64, bytes uint64,
	readFlags BdrvRequestFlags, writeFlags BdrvRequestFlags) error {
	fmt.Println("[raw_copy_range_to] no implementation")
	return nil
}
