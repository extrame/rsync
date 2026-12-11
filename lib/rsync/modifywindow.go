package rsync

// sameTime 对齐 C rsync util1.c:same_time 的秒级语义。
// modifyWindow < 0 表示要求精确相等（含纳秒；gosync 只保留秒，故退化为秒相等）。
// modifyWindow == 0 表示精确秒相等。
// modifyWindow > 0 表示 |f1-f2| <= window 即视为相同。
// 这里只传秒（gosync 的 flist 保存 Unix 秒），与 C 在非 extra_accuracy 下的行为一致。
func sameTime(f1, f2, modifyWindow int64) bool {
	if modifyWindow <= 0 {
		return f1 == f2
	}
	if f2 > f1 {
		return f2-f1 <= modifyWindow
	}
	return f1-f2 <= modifyWindow
}
