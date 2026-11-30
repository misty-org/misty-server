package db

import "strings"

const taskRankDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

const maxTaskRankLength = 64

func taskRankDigit(c byte) int { return strings.IndexByte(taskRankDigits, c) }

func validTaskRank(rank string) bool {
	if rank == "" || len(rank) > maxTaskRankLength {
		return false
	}
	for i := 0; i < len(rank); i++ {
		if taskRankDigit(rank[i]) < 0 {
			return false
		}
	}
	return true
}

func taskRankBetween(before, after string) string {
	if after != "" && before >= after {
		after = ""
	}
	rank := taskRankMidpoint(before, after)
	if len(rank) > maxTaskRankLength {
		return ""
	}
	return rank
}

func taskRankMidpoint(low, high string) string {
	if high != "" {
		shared := 0
		for shared < len(high) {
			digit := byte('0')
			if shared < len(low) {
				digit = low[shared]
			}
			if digit != high[shared] {
				break
			}
			shared++
		}
		if shared > 0 {
			rest := ""
			if shared < len(low) {
				rest = low[shared:]
			}
			return high[:shared] + taskRankMidpoint(rest, high[shared:])
		}
	}
	lowDigit, highDigit := 0, len(taskRankDigits)
	if low != "" {
		lowDigit = taskRankDigit(low[0])
	}
	if high != "" {
		highDigit = taskRankDigit(high[0])
	}
	if highDigit-lowDigit > 1 {
		return string(taskRankDigits[(lowDigit+highDigit)/2])
	}
	if len(high) > 1 {
		return high[:1]
	}
	rest := ""
	if len(low) > 1 {
		rest = low[1:]
	}
	return string(taskRankDigits[lowDigit]) + taskRankMidpoint(rest, "")
}
