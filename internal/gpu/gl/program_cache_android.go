//go:build android

package gl

import (
	"fmt"
	"os"
	"unsafe"
)

const (
	glProgramBinaryLength      = 0x8741
	glNumProgramBinaryFormats  = 0x87FE
	glProgramBinaryRetrievable = 0x8257
	glActiveUniforms           = 0x8B86
)

func initProgramCache(r *Renderer) {
	if glProgramParameteri == nil || glGetProgramBinary == nil || glProgramBinary == nil {
		return
	}
	if os.Getenv("MYGO_SHADER_CACHE") == "0" {
		return
	}
	var numFormats int32
	glGetIntegerv(glNumProgramBinaryFormats, &numFormats)
	if numFormats <= 0 {
		return
	}
	r.progCache = newProgramDiskCache(defaultProgramCacheDir(), vendorString(), rendererString(), versionString())
}

func drainGLErrors() {
	for range 8 {
		if glGetError() == glNoError {
			return
		}
	}
}

func linkProgramCached(r *Renderer, vertex, fragment string) (uint32, error) {
	cache := r.progCache
	var key string
	if cache != nil {
		key = cache.key(vertex, fragment)
		if bin, ok := cache.get(key); ok {
			prog := glCreateProgram()
			glProgramBinary(prog, bin.format, unsafe.Pointer(&bin.data[0]), int32(len(bin.data)))
			var linked int32
			glGetProgramiv(prog, glLinkStatus, &linked)
			var activeUniforms int32
			if linked != 0 {
				glGetProgramiv(prog, glActiveUniforms, &activeUniforms)
			}
			if linked != 0 && activeUniforms > 0 {
				return prog, nil
			}
			drainGLErrors()
			glDeleteProgram(prog)
			cache.remove(key)
		}
	}
	vs, err := compile(glVertexShader, vertex)
	if err != nil {
		return 0, err
	}
	defer glDeleteShader(vs)
	fs, err := compile(glFragmentShader, fragment)
	if err != nil {
		return 0, err
	}
	defer glDeleteShader(fs)
	prog := glCreateProgram()
	glAttachShader(prog, vs)
	glAttachShader(prog, fs)
	if cache != nil {
		glProgramParameteri(prog, glProgramBinaryRetrievable, 1)
	}
	glLinkProgram(prog)
	var ok int32
	if glGetProgramiv(prog, glLinkStatus, &ok); ok == 0 {
		err := fmt.Errorf("gl: cannot link the shader: %s", programLog(prog))
		glDeleteProgram(prog)
		return 0, err
	}
	if cache != nil {
		var binLen int32
		glGetProgramiv(prog, glProgramBinaryLength, &binLen)
		if binLen > 0 && int(binLen) <= progCacheMaxEntry {
			buf := make([]byte, binLen)
			var gotLen int32
			var format uint32
			glGetProgramBinary(prog, binLen, &gotLen, &format, unsafe.Pointer(&buf[0]))
			if glGetError() == glNoError && gotLen > 0 && gotLen <= binLen {
				cache.put(key, format, buf[:gotLen])
			} else {
				drainGLErrors()
			}
		}
	}
	return prog, nil
}
