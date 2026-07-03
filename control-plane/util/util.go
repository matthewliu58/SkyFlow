package util

import (
	"math/rand"
	"time"
)

func GenerateRandomLetters(length int) string {
	rand.Seed(time.Now().UnixNano())                                  // Use current timestamp as random seed
	letters := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ" // Letter range (upper and lower case)
	var result string
	for i := 0; i < length; i++ {
		result += string(letters[rand.Intn(len(letters))]) // Randomly select a character
	}
	return result
}

func GenerateRandomLetters_(length int) string {
	rand.Seed(time.Now().UnixNano())                  // Use current timestamp as random seed
	letters := "abcdefghijklmnopqrstuvwxyz0123456789" // Alphanumeric range
	var result string
	for i := 0; i < length; i++ {
		result += string(letters[rand.Intn(len(letters))]) // Randomly select a character
	}
	return result
}

//func GetPublicIP() (string, error) {
//	resp, err := http.Get("https://icanhazip.com")
//	if err != nil {
//		return "", err
//	}
//	defer resp.Body.Close()
//
//	buf := make([]byte, 1024)
//	n, err := resp.Body.Read(buf)
//	if err != nil {
//		return "", err
//	}
//	return strings.TrimSpace(string(buf[:n])), nil
//}
