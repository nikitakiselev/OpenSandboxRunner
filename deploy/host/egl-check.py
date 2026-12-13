from ctypes import *
egl=CDLL('libEGL.so.1')
egl.eglGetProcAddress.restype=c_void_p
getDevice=CFUNCTYPE(c_uint, c_int, POINTER(c_void_p), POINTER(c_int))(egl.eglGetProcAddress(b'eglQueryDevicesEXT'))
getDisplay=CFUNCTYPE(c_void_p,c_uint,c_void_p,c_void_p)(egl.eglGetProcAddress(b'eglGetPlatformDisplayEXT'))
dev=c_void_p()
num=c_int()
assert getDevice(1,byref(dev),byref(num)) and num.value
dpy=c_void_p(getDisplay(0x313f,dev,None))
assert egl.eglInitialize(dpy,None,None)
assert egl.eglBindAPI(0x30a2)
cfg=c_void_p()
attrs=(c_int*5)(0x3033,1,0x3040,8,0x3038)
assert egl.eglChooseConfig(dpy,attrs,byref(cfg),1,byref(num)) and num.value
egl.eglCreateContext.restype=c_void_p
ctx=c_void_p(egl.eglCreateContext(dpy,cfg,None,None))
assert ctx.value and egl.eglMakeCurrent(dpy,None,None,ctx)
gl=CDLL('libGL.so.1')
gl.glGetString.restype=c_char_p
print(gl.glGetString(0x1f01))
