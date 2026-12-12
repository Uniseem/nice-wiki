// Package try 在当前函数内传播错误。使用这些操作的函数必须以
// defer try.Return(&caught) 开头，最后一个返回值为 caught error。
// 其余返回值用 _ 表示失败时返回零值。返回单个具名 result 时保留出错前的状态。
// 需要区分错误、重试或选择不同的返回值时使用显式分支。make build 检查每个调用点。
package try

import "nice-wiki/libs/platform"

// 只有本包能发出这个信号。Return 不处理运行时异常或业务代码的 panic。
type failure struct{ err error }

func Return(target *error) {
	if v := recover(); v != nil {
		f, ok := v.(failure)
		if !ok {
			panic(v)
		}
		*target = f.err
	}
}

func Check(err error) {
	if err != nil {
		panic(failure{err})
	}
}

func Value[T any](value T, err error) T {
	Check(err)
	return value
}

func Pair[A, B any](a A, b B, err error) (A, B) {
	Check(err)
	return a, b
}

func Triple[A, B, C any](a A, b B, c C, err error) (A, B, C) {
	Check(err)
	return a, b, c
}

func RejectIf(condition bool, code string, retryable bool, message string) {
	if condition {
		Check(platform.NewError(code, retryable, "%s", message))
	}
}

// Map 和 Replace 仅在失败时构造领域错误。
func Map(err error, convert func(error) error) {
	if err != nil {
		panic(failure{convert(err)})
	}
}

func Replace(err error, convert func() error) {
	if err != nil {
		panic(failure{convert()})
	}
}

func IO(err error, code string, retryable bool, message string) {
	if err != nil {
		Check(platform.NormalizeIOError(err, code, retryable, message))
	}
}

func Detail(err error, convert func(error, string) error, message string) {
	if err != nil {
		panic(failure{convert(err, message)})
	}
}
