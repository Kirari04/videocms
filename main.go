package main

import (
	"ch/kirari04/videocms/cmd"
	"ch/kirari04/videocms/config"
	"fmt"
	"os"
)

func main() {
	command := "help"
	if len(os.Args) > 1 {
		command = os.Args[1]
	}
	switch command {
	case "serve:main":
		cmd.ServeMain()
	case "config":
		cmd.Config()
	case "create:user":
		cmd.CreateUser()
	case "delete:user":
		cmd.DeleteUser()
	case "version", "--version", "-v":
		fmt.Println(config.VERSION)
	case "help", "--help", "-h":
		fmt.Println("videocms [serve:main | config | create:user | delete:user | version]")
	default:
		fmt.Fprintln(os.Stderr, "Unknown command. Run videocms help.")
		os.Exit(2)
	}
}
