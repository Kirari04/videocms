package cmd

import (
	"bufio"
	"ch/kirari04/videocms/helpers"
	"ch/kirari04/videocms/models"
	"fmt"
	"os"
	"strings"
	"syscall"

	"golang.org/x/term"
)

func CreateUser() {
	deps, err := InitRuntime()
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}

	reader := bufio.NewReader(os.Stdin)

	fmt.Print("Enter Username: ")
	username, err := reader.ReadString('\n')
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}

	fmt.Print("Enter Password: ")
	bytePassword, err := term.ReadPassword(int(syscall.Stdin))
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}

	fmt.Print("\nEnter IsAdmin[yes|no]: ")
	isAdminRaw, err := reader.ReadString('\n')
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}

	password := string(bytePassword)
	username = strings.TrimSpace(username)
	isAdminRaw = strings.TrimSpace(isAdminRaw)

	if isAdminRaw != "yes" && isAdminRaw != "no" {
		fmt.Println("invalid input IsAdmin: ", isAdminRaw)
		os.Exit(1)
	}
	var isAdmin bool
	if isAdminRaw == "yes" {
		isAdmin = true
	}

	if len(helpers.ValidateStruct(models.UserLoginValidation{Username: username, Password: password})) > 0 {
		fmt.Println("Username must have 3–32 characters and password at least 8 characters and at most 72 bytes")
		os.Exit(1)
	}
	hash, err := helpers.HashPassword(password)
	if err != nil {
		fmt.Println("Password hashing failed")
		os.Exit(1)
	}
	remoteDownloadEnabled := true
	user := models.User{
		Username: username,
		Hash:     hash,
		Admin:    isAdmin,
		Settings: models.UserSettings{
			WebhooksEnabled:       true,
			WebhooksMax:           10,
			MaxRemoteDownloads:    models.DefaultMaxRemoteDownloads,
			RemoteDownloadEnabled: &remoteDownloadEnabled,
		},
	}
	if res := deps.DB.Create(&user); res.Error != nil {
		fmt.Printf("error while creating admin user: %s\n", res.Error.Error())
		os.Exit(1)
	}

	fmt.Println("Created user: ", user.ID, user.Username)
}
