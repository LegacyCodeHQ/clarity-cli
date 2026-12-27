//go:build libgit2probe && cgo

package gitsnapshot

/*
#cgo pkg-config: --static libgit2
#include <git2.h>
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"unsafe"
)

const nativeAvailable = true

func readNative(ctx context.Context, repo, revision string, paths []string) ([]Blob, error) {
	// libgit2 stores error messages in thread-local state.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if code := C.git_libgit2_init(); code < 0 {
		return nil, nativeError("initialize", code)
	}
	defer C.git_libgit2_shutdown()

	location := C.CString(repo)
	defer C.free(unsafe.Pointer(location))
	var repository *C.git_repository
	if code := C.git_repository_open(&repository, location); code < 0 {
		return nil, nativeError("open_repository", code)
	}
	defer C.git_repository_free(repository)

	var index *C.git_index
	var tree *C.git_object
	if revision == Index {
		if code := C.git_repository_index(&index, repository); code < 0 {
			return nil, nativeError("open_index", code)
		}
		defer C.git_index_free(index)
	} else {
		ref := C.CString(revision)
		defer C.free(unsafe.Pointer(ref))
		var object *C.git_object
		if code := C.git_revparse_single(&object, repository, ref); code < 0 {
			return nil, nativeError("resolve_commit", code)
		}
		defer C.git_object_free(object)
		if C.git_object_type(object) != C.GIT_OBJECT_COMMIT {
			return nil, fmt.Errorf("%s is not a commit", revision)
		}
		if code := C.git_object_peel(&tree, object, C.GIT_OBJECT_TREE); code < 0 {
			return nil, nativeError("open_commit_tree", code)
		}
		defer C.git_object_free(tree)
	}

	blobs := make([]Blob, 0, len(paths))
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		blob, err := nativeBlob(repository, index, tree, path)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", path, err)
		}
		blobs = append(blobs, blob)
	}
	return blobs, nil
}

func nativeBlob(repo *C.git_repository, index *C.git_index, tree *C.git_object, path string) (Blob, error) {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))

	var id *C.git_oid
	if index != nil {
		entry := C.git_index_get_bypath(index, name, 0)
		if entry == nil {
			return Blob{}, nil
		}
		if entry.mode == C.GIT_FILEMODE_COMMIT {
			return Blob{}, fmt.Errorf("expected blob, got a submodule")
		}
		id = &entry.id
	} else {
		var entry *C.git_tree_entry
		code := C.git_tree_entry_bypath(&entry, (*C.git_tree)(unsafe.Pointer(tree)), name)
		switch {
		case code == C.GIT_ENOTFOUND:
			return Blob{}, nil
		case code < 0:
			return Blob{}, nativeError("lookup_tree_path", code)
		}
		defer C.git_tree_entry_free(entry)
		if C.git_tree_entry_type(entry) != C.GIT_OBJECT_BLOB {
			return Blob{}, fmt.Errorf("expected a blob at tree path")
		}
		id = C.git_tree_entry_id(entry)
	}

	var blob *C.git_blob
	if code := C.git_blob_lookup(&blob, repo, id); code < 0 {
		return Blob{}, nativeError("lookup_blob", code)
	}
	defer C.git_blob_free(blob)
	size := C.git_blob_rawsize(blob)
	if size > math.MaxInt32 {
		return Blob{}, fmt.Errorf("blob exceeds probe copy limit")
	}
	return Blob{Data: C.GoBytes(C.git_blob_rawcontent(blob), C.int(size)), Present: true}, nil
}

func nativeError(operation string, code C.int) error {
	err := &nativeGitError{operation: operation, code: int(code)}
	if last := C.git_error_last(); last != nil {
		err.detail = C.GoString(last.message)
	}
	return err
}
