package usage

import "testing"

// 并列的账户 / 模型必须按首次出现顺序稳定输出（Python 的 dict 插入序 + 稳定
// 排序），不能因为遍历 Go map 的随机次序而让 /usage/by-account 每次抖动。
func TestBuildByAccountTieOrderIsStable(t *testing.T) {
	rows := []Row{
		{Account: "a", Model: "m1", TotalTokens: 10},
		{Account: "a", Model: "m2", TotalTokens: 10},
		{Account: "b", Model: "m1", TotalTokens: 20},
		{Account: "c", Model: "m3", TotalTokens: 10},
	}
	for i := 0; i < 50; i++ {
		out := BuildByAccount(rows)
		if len(out) != 3 {
			t.Fatalf("len(out) = %d, 期望 3", len(out))
		}
		wantAccounts := []string{"a", "b", "c"} // a、b 都是 20 tokens 并列，按首次出现序
		for j, want := range wantAccounts {
			if out[j]["account"] != want {
				t.Fatalf("第 %d 次第 %d 个账户 = %v, 期望 %s", i, j, out[j]["account"], want)
			}
		}
		models, _ := out[0]["models"].([][2]any)
		if len(models) != 2 || models[0][0] != "m1" || models[1][0] != "m2" {
			t.Fatalf("账户 a 的并列模型顺序不稳定: %v", out[0]["models"])
		}
	}
}
