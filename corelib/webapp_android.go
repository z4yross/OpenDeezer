//go:build webapp && android

package main

// JNI entry points of the Android web app (gui/android-web): the Kotlin class
// io.github.z4yross.opendeezer.Native declares these as external functions and
// loads this package built with
//
//	GOOS=android go build -buildmode=c-shared -tags webapp ./corelib
//
// as libopendeezer.so. Everything of substance is in webapp_shell.go; this
// file only converts arguments. The engine never calls into Java: what the
// shell must react to (a sign-in request) it waits for in a blocking call on a
// thread of its own.
//
// The ARL passes through loginFinish on its way to the web server's login. It
// is never logged and never returned.

/*
#include <jni.h>
#include <stdlib.h>

static const char* od_chars(JNIEnv* env, jstring s) {
	return s == NULL ? NULL : (*env)->GetStringUTFChars(env, s, NULL);
}
static void od_release(JNIEnv* env, jstring s, const char* chars) {
	if (chars != NULL) (*env)->ReleaseStringUTFChars(env, s, chars);
}
static jstring od_new(JNIEnv* env, const char* chars) {
	return (*env)->NewStringUTF(env, chars);
}
*/
import "C"

import (
	"encoding/json"
	"unsafe"

	"github.com/Cycl0o0/OpenDeezer/v3/gui/android-web/webui"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webshell"
)

// jniString copies a Java string. The names, paths and tokens that come
// through here are ASCII or BMP text, for which JNI's modified UTF-8 is UTF-8.
func jniString(env *C.JNIEnv, s C.jstring) string {
	chars := C.od_chars(env, s)
	if chars == nil {
		return ""
	}
	defer C.od_release(env, s, chars)
	return C.GoString(chars)
}

// jniNew makes a Java string from ASCII text (see webshell.ASCIIJSON).
func jniNew(env *C.JNIEnv, s string) C.jstring {
	cs := C.CString(s)
	defer C.free(unsafe.Pointer(cs))
	return C.od_new(env, cs)
}

func jniBool(b bool) C.jboolean {
	if b {
		return C.JNI_TRUE
	}
	return C.JNI_FALSE
}

// start(dataDir, port) starts the engine's web server, or returns the running
// one. The answer is JSON: {"url","cookie","secret"} or {"error"}.
//
//export Java_io_github_z4yross_opendeezer_Native_start
func Java_io_github_z4yross_opendeezer_Native_start(env *C.JNIEnv, cls C.jclass, dataDir C.jstring, port C.jint) C.jstring {
	var out any
	static, err := webui.FS()
	if err == nil {
		var info shellInfo
		info, err = shellStart(shellOptions{DataDir: jniString(env, dataDir), Port: int(port), Static: static})
		out = info
	}
	if err != nil {
		out = map[string]string{"error": err.Error()}
	}
	b, _ := json.Marshal(out)
	return jniNew(env, webshell.ASCIIJSON(string(b)))
}

// state() is the now-playing state for the media notification, as JSON.
//
//export Java_io_github_z4yross_opendeezer_Native_state
func Java_io_github_z4yross_opendeezer_Native_state(env *C.JNIEnv, cls C.jclass) C.jstring {
	return jniNew(env, shellStateJSON())
}

// command(name, arg) runs a transport command (see shellCommand).
//
//export Java_io_github_z4yross_opendeezer_Native_command
func Java_io_github_z4yross_opendeezer_Native_command(env *C.JNIEnv, cls C.jclass, name C.jstring, arg C.jlong) C.jboolean {
	return jniBool(shellCommand(jniString(env, name), int64(arg)))
}

// loginAwait(after) blocks until the UI asks for the sign-in screen.
//
//export Java_io_github_z4yross_opendeezer_Native_loginAwait
func Java_io_github_z4yross_opendeezer_Native_loginAwait(env *C.JNIEnv, cls C.jclass, after C.jlong) C.jlong {
	return C.jlong(shellLoginAwait(int64(after)))
}

// loginPending(id) reports whether sign-in request id still waits for an answer.
//
//export Java_io_github_z4yross_opendeezer_Native_loginPending
func Java_io_github_z4yross_opendeezer_Native_loginPending(env *C.JNIEnv, cls C.jclass, id C.jlong) C.jboolean {
	return jniBool(shellLoginPending(int64(id)))
}

// loginFinish(id, arl) answers sign-in request id; a null or empty arl means
// the screen was closed without a session.
//
//export Java_io_github_z4yross_opendeezer_Native_loginFinish
func Java_io_github_z4yross_opendeezer_Native_loginFinish(env *C.JNIEnv, cls C.jclass, id C.jlong, arl C.jstring) C.jboolean {
	return jniBool(shellLoginFinish(int64(id), jniString(env, arl)))
}
