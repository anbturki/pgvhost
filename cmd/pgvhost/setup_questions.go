package main

import (
	"fmt"

	"github.com/anbturki/pgvhost/internal/config"
)

func (p *setupPlan) askAll(prompt *prompt, folder string) error {
	fmt.Print("Databases are reached as <name>.<domain>, such as shop.db.example.com.\n\n")
	if err := prompt.ask("Domain", "", p.setDomain); err != nil {
		return err
	}
	for {
		if err := p.askDatabase(prompt, folder); err != nil {
			return err
		}
		more, err := prompt.choose("Another database?", "No", "Yes")
		if err != nil {
			return err
		}
		if more == 0 {
			break
		}
	}
	if err := p.askCertificate(prompt, folder); err != nil {
		return err
	}
	return prompt.ask("\nPort for Postgres clients", fmt.Sprint(defaultClientPort), p.setPort)
}

// askDatabase asks for one database until it is well formed and answers, or is kept all the same.
func (p *setupPlan) askDatabase(prompt *prompt, folder string) error {
	for {
		route, err := p.askRoute(prompt, folder)
		if err != nil {
			return err
		}
		checked, err := config.CheckRoutes(append(p.routes[:len(p.routes):len(p.routes)], route))
		if err != nil {
			fmt.Printf("%v\nLet us do this database again.\n", err)
			continue
		}
		keeps, err := askUntilAnswers(prompt, func() error { return checkDatabase(checked[len(checked)-1]) })
		if err != nil {
			return err
		}
		if keeps {
			p.routes = append(p.routes, route)
			return nil
		}
	}
}

func askUntilAnswers(prompt *prompt, check func() error) (keeps bool, err error) {
	for {
		problem := check()
		if problem == nil {
			return true, nil
		}
		fmt.Println(problem)
		choice, err := prompt.choose("What now?", "Try again", "Enter this database again", "Keep it as it is")
		if err != nil {
			return false, err
		}
		if choice > 0 {
			return choice == 2, nil
		}
	}
}

func (p *setupPlan) askRoute(prompt *prompt, folder string) (config.Route, error) {
	var name string
	var upstream config.Upstream
	fmt.Printf("\nDatabase %d\n", len(p.routes)+1)
	err := prompt.ask("Name, such as shop", "", func(answer string) error {
		name = answer
		_, err := config.CheckRoutes([]config.Route{p.route(name, config.Upstream{Host: "probe"})})
		return err
	})
	if err != nil {
		return config.Route{}, err
	}
	err = prompt.ask("Host or address of its server", "", func(answer string) error {
		if answer == "" {
			return fmt.Errorf("a host is needed")
		}
		upstream.Host = answer
		return nil
	})
	if err != nil {
		return config.Route{}, err
	}
	err = prompt.ask("Port of its server", fmt.Sprint(defaultClientPort), func(answer string) (err error) {
		upstream.Port, err = parsePort(answer)
		return err
	})
	if err != nil {
		return config.Route{}, err
	}
	err = prompt.ask("Database name there (empty: the one each client asks for)", "", func(answer string) error {
		upstream.Database = answer
		return nil
	})
	if err != nil {
		return config.Route{}, err
	}
	encryption, err := prompt.choose("Encryption between the router and this server?",
		"Yes, and check its certificate", "No, the network between them is private")
	if err != nil {
		return config.Route{}, err
	}
	upstream.TLS = config.TLSVerifyFull
	if encryption == 1 {
		upstream.TLS = config.TLSDisable
		return p.route(name, upstream), nil
	}
	err = prompt.ask("File of the authority that signed its certificate (empty: a public one)", "", func(answer string) error {
		upstream.CAFile = within(folder, answer)
		return nil
	})
	return p.route(name, upstream), err
}

func (p *setupPlan) askCertificate(prompt *prompt, folder string) error {
	fmt.Println()
	choice, err := prompt.choose("Certificate that clients see, for *."+p.domain+"?",
		"I have one", "Make one for local use, in the folder "+within(folder, devCertFolder))
	if err != nil {
		return err
	}
	if choice == 1 {
		p.useCertificate(folder, "", "", true)
		return nil
	}
	fmt.Println("Files are looked up from", folder)
	for {
		var certificate, key string
		err := prompt.ask("Certificate file, with its chain", "", func(answer string) error {
			certificate = answer
			return nil
		})
		if err != nil {
			return err
		}
		err = prompt.ask("Private key file", "", func(answer string) error {
			key = answer
			return nil
		})
		if err != nil {
			return err
		}
		p.useCertificate(folder, certificate, key, false)
		problem := checkCertificate(p.certificate, p.hostnames())
		if problem == nil {
			return nil
		}
		fmt.Println(problem)
	}
}
